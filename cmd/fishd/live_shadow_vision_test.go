//go:build live_shadow && (windows || unix)

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	perceptionadapter "RaiseMyFish/internal/adapters/perception"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/watch"
	"go.uber.org/zap/zaptest"
)

// 本地录像夹具只提供视频文件，抽帧、读图和入库由看播的现有实现负责。
type localVisionClip struct {
	path     string
	recorded chan<- time.Time
}

func (clip localVisionClip) Record(ctx context.Context, _ int) (string, error) {
	select {
	case clip.recorded <- time.Now().UTC():
		return clip.path, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestLocalWatchVisionPipeline(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { testLocalWatchVisionPipeline(t, 0, 1) })
	t.Run("delayed_15s", func(t *testing.T) { testLocalWatchVisionPipeline(t, 15*time.Second, 0) })
}

func testLocalWatchVisionPipeline(t *testing.T, responseDelay time.Duration, wantRoomReplies int) {
	t.Helper()
	const (
		roomID      = "35791"
		threadID    = "live:" + roomID
		model       = "vision-local"
		description = "合成红蓝色块由红色切换为蓝色。"
	)
	dir := t.TempDir()
	ffmpeg, err := exec.LookPath("ffmpeg")
	shadowOK(t, err)
	ffprobe, err := exec.LookPath("ffprobe")
	shadowOK(t, err)
	// 各一秒的红蓝色块。正常抽帧时刻为 0.5 和 1.5 秒。
	video := filepath.Join(dir, "red-blue.mp4")
	shadowCommand(t, 20*time.Second, dir, shadowEnvironment(), ffmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", "color=c=red:s=160x96:r=8:d=1",
		"-f", "lavfi", "-i", "color=c=blue:s=160x96:r=8:d=1",
		"-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0[out]",
		"-map", "[out]", "-an", "-c:v", "mpeg4", "-threads", "1", "-pix_fmt", "yuv420p", video)
	dsn, _ := startShadowPostgres(t, dir)
	type requestEvidence struct {
		at    time.Time
		sizes []image.Point
		err   error
	}
	received := make(chan requestEvidence, 1)
	allowResponse := make(chan struct{})
	release := sync.OnceFunc(func() { close(allowResponse) })
	vision := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := time.Now().UTC()
		sizes, err := inspectLocalVisionRequest(r, model)
		select {
		case received <- requestEvidence{at: at, sizes: sizes, err: err}:
		default:
		}
		if err != nil {
			http.Error(w, "unexpected local vision request", http.StatusBadRequest)
			return
		}
		select {
		case <-allowResponse:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, description)
	}))
	t.Cleanup(vision.Close)
	t.Cleanup(release)

	cfg := config.Default()
	cfg.DB.DSNEnv, cfg.DB.MigrateOnStart = "FISH_LOCAL_VISION_TEST_DSN", true
	cfg.Persona.Dir = filepath.Join("..", "..", "personas", "dafeiyu")
	cfg.Channels = config.Channels{}
	cfg.Action.DryRun, cfg.Action.AutoApproveLive = true, true
	cfg.LLM.Enabled, cfg.Web.Enabled = false, false
	cfg.Memory.EmbeddingEnabled, cfg.Knowledge.Enabled = false, false
	cfg.Tools.WebSearchURL, cfg.Tools.WebSearchFallbacks = "", nil
	cfg.Watch.Enabled, cfg.Watch.AutoStart = true, true
	cfg.Watch.VisionEnabled, cfg.Watch.AudioEnabled = true, false
	cfg.Watch.RoomID = roomID
	cfg.Watch.CookieEnv, cfg.Watch.CookieFileEnv = "FISH_LOCAL_VISION_UNUSED_COOKIE", ""
	cfg.Watch.FFmpegPath, cfg.Watch.FFprobePath, cfg.Watch.TempDir = ffmpeg, ffprobe, dir
	cfg.Watch.Seconds, cfg.Watch.Frames, cfg.Watch.IntervalSeconds = 2, 2, 60
	cfg.Watch.VisionBaseURL, cfg.Watch.VisionModel, cfg.Watch.VisionTimeoutSeconds = vision.URL+"/v1", model, 30
	t.Setenv(cfg.DB.DSNEnv, dsn)
	t.Setenv(cfg.Watch.CookieEnv, "")
	shadowOK(t, cfg.Validate())

	service, err := app.New(t.Context(), cfg)
	shadowOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shadowOK(t, service.Close(ctx))
	})
	if service.WatchSource != nil {
		t.Fatal("缺少凭据时不应装配直播取流")
	}
	framer, err := watch.NewFFmpegFramer(watch.FFmpegFramerOptions{
		FFmpegPath: cfg.Watch.FFmpegPath, FFprobePath: cfg.Watch.FFprobePath, TempDir: cfg.Watch.TempDir,
	})
	shadowOK(t, err)
	describer, err := watch.NewOpenAIDescriber(cfg.Watch.VisionBaseURL, "", model, vision.Client(),
		time.Duration(cfg.Watch.VisionTimeoutSeconds)*time.Second, nil)
	shadowOK(t, err)
	recorded := make(chan time.Time, 1)
	clip := localVisionClip{path: video, recorded: recorded}
	pipeline, err := watch.NewPipeline(clip, framer, describer, nil, nil, watch.PipelineOptions{
		Seconds: cfg.Watch.Seconds, Frames: cfg.Watch.Frames, DisableAudio: true, Logger: zaptest.NewLogger(t),
	})
	shadowOK(t, err)
	service.WatchSource, err = perceptionadapter.NewPipelineSource(pipeline)
	shadowOK(t, err)
	// 从另一个连接池检查持久化，避免只验证应用内的状态投影。
	db, err := postgres.Open(t.Context(), dsn, 3*time.Second, postgres.PoolOptions{})
	shadowOK(t, err)
	t.Cleanup(func() { shadowOK(t, db.Close()) })

	runCtx, cancelRun := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = service.Run(runCtx, time.Minute)
		close(done)
	}()
	t.Cleanup(func() {
		cancelRun()
		select {
		case <-done:
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				t.Error(runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("后台看播未按时退出")
		}
	})

	var request requestEvidence
	select {
	case request = <-received:
		shadowOK(t, request.err)
	case <-done:
		t.Fatalf("收到视觉请求前 App 已退出：%v", runErr)
	case <-time.After(12 * time.Second):
		t.Fatalf("没有收到视觉请求，看播状态：%+v", service.WatchStatus())
	}
	readObservations := func() []perception.Observation {
		ctx, cancel := shadowCallContext(t)
		defer cancel()
		rows, err := db.Perception.PublicVisualObservations(ctx, perception.VisualQuery{ThreadID: threadID, Limit: 10})
		shadowOK(t, err)
		return rows
	}
	if len(readObservations()) != 0 {
		t.Fatal("放行视觉响应前已有观察入库")
	}
	captureReturnedAt := <-recorded
	if responseDelay > 0 {
		timer := time.NewTimer(time.Until(captureReturnedAt.Add(responseDelay)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-done:
			t.Fatalf("放行视觉响应前 App 已退出：%v", runErr)
		}
	}
	responseReleasedAt := time.Now().UTC()
	if responseReleasedAt.Sub(captureReturnedAt) < responseDelay {
		t.Fatal("视觉响应早于夹具要求的延迟")
	}
	release()
	var status app.WatchStatus
	shadowEventually(t, "后台看播完成观察入库", func() bool {
		status = service.WatchStatus()
		if status.ConsecutiveFailures > 0 {
			t.Fatalf("后台看播失败：%s", status.LastError)
		}
		return status.LastSuccessAt != nil
	})
	rows := readObservations()
	if len(rows) != 1 || len(status.RecentObservations) != 1 {
		t.Fatalf("期望一条持久化观察及对应状态，实际为 %d / %d", len(rows), len(status.RecentObservations))
	}
	value, ref := rows[0], status.RecentObservations[0]
	if value.ID == "" || value.ID != ref.ID || value.Source != "watch" ||
		value.ThreadID != threadID || ref.ThreadID != threadID || status.LastThreadID != threadID ||
		value.StreamID != roomID || ref.StreamID != roomID || status.LastStreamID != roomID ||
		value.Modality != perception.ModalityVideo || ref.Modality != string(perception.ModalityVideo) ||
		value.Scope != event.ScopeRoom || status.VisionState != "available" ||
		value.Summary != "画面："+description {
		t.Fatalf("视觉观察的摘要、线程或来源不符：%+v / %+v", value, ref)
	}
	// 两条弹幕在摘要入库后到达，延迟用例只有视觉证据过期。
	roomReplies := checkLocalVisionRoomReply(t, service, db, value, wantRoomReplies)
	// 本地录制夹具直接返回已有文件，起止时间可能落在 PostgreSQL 的同一微秒。
	if status.LastRunAt == nil || value.Start.Before(status.LastRunAt.Truncate(time.Microsecond)) ||
		value.Start.After(captureReturnedAt) || value.End.Before(captureReturnedAt.Truncate(time.Microsecond)) ||
		value.End.After(request.at) || value.Start.After(value.End) ||
		!value.End.Equal(ref.End.Truncate(time.Microsecond)) {
		t.Errorf("素材采集时间不符：start=%s end=%s 录制返回=%s 视觉请求=%s",
			value.Start, value.End, captureReturnedAt, request.at)
	}
	if status.LastVisionAt == nil || status.LastVisionAt.Before(responseReleasedAt) ||
		status.LastSuccessAt.Before(*status.LastVisionAt) {
		t.Fatal("看播处理成功时间应记录在视觉响应之后")
	}
	var total int
	shadowOK(t, db.DB.WithContext(t.Context()).Raw("SELECT count(*) FROM perception_observation").Scan(&total).Error)
	if total != 1 {
		t.Fatalf("观察写入了额外线程或模态：共 %d 条", total)
	}
	t.Logf("视觉 HTTP 请求携带 %d 张有效 JPEG，按顺序读到红、蓝画面，尺寸 %v", len(request.sizes), request.sizes)
	t.Logf("线程 %s 入库 1 条观察，采集结束至看播成功 %s，房间机会 %d",
		threadID, status.LastSuccessAt.Sub(value.End).Round(time.Millisecond), roomReplies)
}

func checkLocalVisionRoomReply(t *testing.T, service *app.App, db *postgres.Store, visual perception.Observation, want int) int {
	t.Helper()
	ctx, cancel := shadowCallContext(t)
	defer cancel()
	now := time.Now().UTC()
	messages := []event.Event{
		{ID: "vision-chat-a", ActorID: "501", Text: "红蓝色块刚切换了"},
		{ID: "vision-chat-b", ActorID: "502", Text: "这个红蓝色块很醒目"},
	}
	for _, msg := range messages {
		hints := event.ClassifyMessage(msg.Text, service.Config.Identity.SelfID, service.Config.Identity.SelfName, false)
		msg.Source, msg.Channel, msg.Kind, msg.Scope = "vision-replay", event.ChannelLive, event.KindMessage, event.ScopePublic
		msg.ThreadID, msg.OccurredAt, msg.ReceivedAt = visual.ThreadID, now, now
		msg.AddresseeID, msg.Salience, msg.Tags = hints.AddresseeID, hints.Salience, hints.Tags
		_, err := service.Ingest(ctx, msg)
		shadowOK(t, err)
	}
	shadowOK(t, service.Room.Wait(ctx, visual.ThreadID))
	first, err := service.Tick(ctx)
	shadowOK(t, err)
	if first.Opportunities != want {
		t.Errorf("同题新弹幕应产生 %d 个房间机会，实际 %d 个", want, first.Opportunities)
	}
	second, err := service.Tick(ctx)
	shadowOK(t, err)
	if second.Opportunities != 0 {
		t.Errorf("重复评估产生了 %d 个额外机会", second.Opportunities)
	}
	opportunities, err := db.Attention.ListOpportunities(ctx, "", 10)
	shadowOK(t, err)
	if len(opportunities) != want {
		t.Errorf("持久机会数量不符：%d", len(opportunities))
		return first.Opportunities
	}
	if want == 0 {
		return first.Opportunities
	}
	op := opportunities[0]
	ids := slices.Clone(op.EventIDs)
	slices.Sort(ids)
	if op.Kind != attention.KindLiveRoom || op.Status != attention.StatusCompleted || op.AddresseeID != "" ||
		op.ObservationID != visual.ID || !slices.Equal(ids, []string{messages[0].ID, messages[1].ID}) {
		t.Fatalf("房间机会未绑定本轮观察和弹幕：%+v", op)
	}
	act, err := db.Actions.GetByKey(ctx, "reply:"+op.ID)
	shadowOK(t, err)
	var confirmations int
	shadowOK(t, db.DB.WithContext(ctx).Raw("SELECT count(*) FROM receipt WHERE action_id=? AND verified AND evidence='dryrun'", act.ID).Scan(&confirmations).Error)
	if !act.Said() || confirmations != 1 {
		t.Fatalf("房间回应应有一条模拟确认，实际 %d 条", confirmations)
	}
	return first.Opportunities
}

func inspectLocalVisionRequest(r *http.Request, model string) ([]image.Point, error) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Content-Type") != "application/json" {
		return nil, errors.New("视觉请求方法、路径或内容类型不符")
	}
	var request struct {
		Model    string
		Messages []struct {
			Role    string
			Content []struct {
				Type     string
				Text     string
				ImageURL struct{ URL string } `json:"image_url"`
			}
		}
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&request); err != nil {
		return nil, fmt.Errorf("解码视觉请求：%w", err)
	}
	if request.Model != model || len(request.Messages) != 1 || request.Messages[0].Role != "user" {
		return nil, errors.New("视觉请求模型或消息角色不符")
	}
	parts := request.Messages[0].Content
	if len(parts) != 3 || parts[0].Type != "text" || strings.TrimSpace(parts[0].Text) == "" {
		return nil, errors.New("视觉请求应包含提示词及两张图")
	}
	var sizes []image.Point
	for i, part := range parts[1:] {
		encoded, ok := strings.CutPrefix(part.ImageURL.URL, "data:image/jpeg;base64,")
		if part.Type != "image_url" || !ok {
			return nil, fmt.Errorf("第 %d 帧未作为 JPEG data URI 发送", i+1)
		}
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("解码第 %d 帧的 Base64：%w", i+1, err)
		}
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("解码第 %d 帧的 JPEG：%w", i+1, err)
		}
		bounds := img.Bounds()
		size := bounds.Size()
		r, g, b, _ := img.At(bounds.Min.X+size.X/2, bounds.Min.Y+size.Y/2).RGBA()
		dominant, other := r, b
		if i == 1 {
			dominant, other = b, r
		}
		if size.X*96 != size.Y*160 || dominant < 40_000 || dominant < 3*other || dominant < 3*g {
			return nil, fmt.Errorf("第 %d 帧的画面颜色或宽高比不符", i+1)
		}
		sizes = append(sizes, size)
	}
	return sizes, nil
}
