package comment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/core/channel"
	coreevent "RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

const (
	ownedBaselineKey = "assets:baseline"
	ownedLegacyFloor = "assets:legacy-floor"
	ownedPageBudget  = 8
	assetPollBatch   = 4
	ownedReplyChecks = 12
)

// OwnedSource 轮询登录账号自己的投稿和动态。水位仅在所有入站被应用确认后推进。
type OwnedSource struct {
	client   *bili.Client
	reader   *Collector
	store    channel.ContinuityStore
	cookie   string
	account  string
	now      func() time.Time
	baseline time.Time
	legacyAt time.Time

	targets   []Target
	nextAsset int
	refreshAt time.Time
	inventory map[Target]int
	roots     map[Target][]string
	rootIndex map[Target]int
	scans     map[string]*ownedScan
}

type ownedScan struct {
	baseTime int64
	baseID   string
	count    int
	nextPage int
	previous []apiReply
	items    []apiReply
}

func NewOwnedSource(client *bili.Client, cookie, selfID, api string, timeout time.Duration, store channel.ContinuityStore, log *zap.Logger) *OwnedSource {
	return &OwnedSource{
		client: client, cookie: cookie, account: strings.TrimSpace(selfID), store: store, now: time.Now,
		reader: &Collector{options: Options{SelfID: selfID, APIRoot: api, HTTPTimeout: timeout},
			client: &http.Client{Timeout: timeout}, log: log},
		inventory: map[Target]int{}, roots: map[Target][]string{}, rootIndex: map[Target]int{},
		scans: map[string]*ownedScan{},
	}
}

// Poll 轮流扫描目标与根楼层，避免最新作品一直占用轮询预算。
func (s *OwnedSource) Poll(ctx context.Context, ingest func(context.Context, event.Event) error) error {
	return s.PollWithFeed(ctx, ingest, nil)
}

// PollWithFeed 先验证账号、固定旧水位，再独立推进通知和作品游标。
func (s *OwnedSource) PollWithFeed(ctx context.Context, ingest func(context.Context, event.Event) error, feed func(context.Context, func(context.Context, event.Event) error) error) error {
	refresh := len(s.targets) == 0 || !s.now().Before(s.refreshAt)
	if refresh {
		if err := s.prepare(ctx); err != nil {
			return err
		}
	}
	// 通知游标只有在回调成功后才推进。遇到基线或缺页通知时，先让作品增量落库。
	if feed == nil {
		return s.pollAssets(ctx, ingest, refresh)
	}
	polled := false
	feedErr := feed(ctx, func(ctx context.Context, notification event.Event) error {
		var meta struct {
			Post string `json:"post_baseline"`
			OID  string `json:"oid"`
			Type int    `json:"comment_type"`
		}
		if err := json.Unmarshal(notification.Meta, &meta); err != nil {
			return err
		}
		if meta.Post != "false" {
			return ingest(ctx, notification)
		}
		if !polled {
			polled = true
			if err := s.pollAssets(ctx, withNotificationContext(notification, ingest), refresh); err != nil {
				return err
			}
		}
		// 作品按批轮询，当前轮可能仍在补页或尚未轮到该作品。新评论由作品游标负责，
		// 禁止没有增量资格的通知提前占用持久事件 ID。
		if notification.At.After(s.baseline) && slices.Contains(s.targets, Target{OID: meta.OID, Type: meta.Type}) {
			return nil
		}
		return ingest(ctx, notification)
	})
	if polled {
		return feedErr
	}
	return errors.Join(feedErr, s.pollAssets(ctx, ingest, refresh))
}

// 只补充同一楼层的展示上下文，水位、回复对象和人工回复核验沿用作品证据。
func withNotificationContext(note event.Event, ingest func(context.Context, event.Event) error) func(context.Context, event.Event) error {
	return func(ctx context.Context, owned event.Event) error {
		if owned.ID != note.ID {
			return ingest(ctx, owned)
		}
		var src, dst map[string]json.RawMessage
		if err := json.Unmarshal(note.Meta, &src); err != nil {
			return err
		}
		if err := json.Unmarshal(owned.Meta, &dst); err != nil {
			return err
		}
		for _, key := range []string{"topic_title", "root_text", "parent_text"} {
			if value, ok := src[key]; ok {
				dst[key] = value
			}
		}
		meta, err := json.Marshal(dst)
		if err != nil {
			return err
		}
		owned.Meta = meta
		return ingest(ctx, owned)
	}
}

func (s *OwnedSource) pollAssets(ctx context.Context, ingest func(context.Context, event.Event) error, refresh bool) error {
	if refresh {
		targets, err := DiscoverOwned(ctx, s.client, s.account)
		if err != nil {
			return err
		}
		s.targets = targets
		s.refreshAt = s.now().Add(10 * time.Minute)
	}
	if len(s.targets) == 0 {
		return nil
	}
	var pollErrors []error
	for i := 0; i < min(assetPollBatch, len(s.targets)); i++ {
		target := s.targets[s.nextAsset%len(s.targets)]
		s.nextAsset = (s.nextAsset + 1) % len(s.targets)
		if err := s.pollStream(ctx, target, "", ingest); err != nil {
			pollErrors = append(pollErrors, err)
			continue
		}
		// 定期发现较老的根楼层，包含首条楼中楼刚出现的旧评论。
		if err := s.discoverRoots(ctx, target); err != nil {
			pollErrors = append(pollErrors, err)
		}
		if roots := s.roots[target]; len(roots) > 0 {
			idx := s.rootIndex[target] % len(roots)
			s.rootIndex[target] = (idx + 1) % len(roots)
			if err := s.pollStream(ctx, target, roots[idx], ingest); err != nil {
				pollErrors = append(pollErrors, err)
			}
		}
	}
	return errors.Join(pollErrors...)
}

func (s *OwnedSource) prepare(ctx context.Context) error {
	user, err := s.client.Nav(ctx)
	if err != nil {
		return fmt.Errorf("验证评论账号：%w", err)
	}
	if user.MID != s.account {
		return errors.New("评论采集账号与当前登录账号不一致")
	}
	if s.baseline.IsZero() {
		record, exists, err := s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, ownedBaselineKey)
		if err != nil {
			return err
		}
		if !exists || record.CursorTime == nil {
			at := s.now().UTC().Truncate(time.Second)
			record = channel.CursorRecord{AccountID: s.account, Channel: coreevent.ChannelComment,
				TargetKey: ownedBaselineKey, CursorTime: &at, Initialized: true, UpdatedAt: at}
			if err := s.store.SaveCursor(ctx, record); err != nil {
				return err
			}
			record, exists, err = s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, ownedBaselineKey)
			if err != nil {
				return err
			}
			if !exists || record.CursorTime == nil {
				return errors.New("自有评论初始水位未落盘")
			}
		}
		s.baseline = record.CursorTime.UTC()
		s.legacyAt, err = s.loadLegacyFloor(ctx)
		if err != nil {
			s.baseline = time.Time{}
			return err
		}
		if err := s.restoreKnownRoots(ctx); err != nil {
			s.baseline = time.Time{}
			return err
		}
	}
	return nil
}

// loadLegacyFloor 固定旧采集器最后完整轮询时刻，只补这一刻到自有作品采集首轮间的缺口。
func (s *OwnedSource) loadLegacyFloor(ctx context.Context) (time.Time, error) {
	state, found, err := s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, ownedLegacyFloor)
	if err != nil {
		return time.Time{}, err
	}
	if found && state.CursorTime != nil {
		return state.CursorTime.UTC(), nil
	}
	var floor time.Time
	for _, feed := range []string{"reply", "at"} {
		legacy, ok, err := s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, feed)
		if err != nil {
			return time.Time{}, err
		}
		if !ok || !legacy.Initialized || legacy.CursorTime == nil || legacy.CursorTime.IsZero() ||
			legacy.UpdatedAt.IsZero() || !legacy.UpdatedAt.Before(s.baseline) ||
			legacy.UpdatedAt.Before(*legacy.CursorTime) ||
			(legacy.PendingFromSeq != "" && legacy.PendingFromSeq != "0") || legacy.GapReason != "" {
			return time.Time{}, nil
		}
		if floor.IsZero() || legacy.UpdatedAt.Before(floor) {
			floor = legacy.UpdatedAt.UTC().Truncate(time.Second)
		}
	}
	state = channel.CursorRecord{AccountID: s.account, Channel: coreevent.ChannelComment,
		TargetKey: ownedLegacyFloor, CursorTime: &floor, Initialized: true, UpdatedAt: s.now().UTC()}
	if err := s.store.SaveCursor(ctx, state); err != nil {
		return time.Time{}, err
	}
	state, found, err = s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, ownedLegacyFloor)
	if err != nil {
		return time.Time{}, err
	}
	if !found || state.CursorTime == nil {
		return time.Time{}, errors.New("旧评论续接水位未落盘")
	}
	return state.CursorTime.UTC(), nil
}

func (s *OwnedSource) restoreKnownRoots(ctx context.Context) error {
	records, err := s.store.ListCursors(ctx, s.account, coreevent.ChannelComment)
	if err != nil {
		return err
	}
	for _, record := range records {
		key, ok := strings.CutPrefix(record.TargetKey, "asset:")
		if !ok {
			continue
		}
		targetKey, root, ok := strings.Cut(key, ":root:")
		kind, oid, qualified := strings.Cut(targetKey, ":")
		n, parseErr := strconv.Atoi(kind)
		if !ok || !qualified || parseErr != nil || !positiveID.MatchString(root) || !positiveID.MatchString(oid) {
			continue
		}
		target := Target{Type: n, OID: oid}
		if !slices.Contains(s.roots[target], root) {
			s.roots[target] = append(s.roots[target], root)
		}
	}
	return nil
}

// DiscoverOwned 读取所有投稿与自有动态的评论目标。动态引用的他人投稿不加入。
func DiscoverOwned(ctx context.Context, client *bili.Client, account string) ([]Target, error) {
	var targets []Target
	videoPages := make(map[string]struct{})
	for page := 1; ; page++ {
		videos, more, err := client.SpaceVideosPage(ctx, account, page, 50)
		if err != nil {
			return nil, fmt.Errorf("扫描自有视频第 %d 页：%w", page, err)
		}
		if len(videos) > 0 {
			first := videos[0].AID
			if _, repeated := videoPages[first]; repeated {
				return nil, errors.New("自有视频目录重复返回同一页")
			}
			videoPages[first] = struct{}{}
		} else if more {
			return nil, errors.New("自有视频目录返回空的中间页")
		}
		for _, video := range videos {
			targets = append(targets, Target{OID: video.AID, Type: TypeVideo})
		}
		if !more {
			break
		}
	}
	var offset string
	dynamicPages := make(map[string]struct{})
	for {
		dynamics, next, err := client.SpaceDynamicsPage(ctx, account, offset)
		if err != nil {
			return nil, fmt.Errorf("扫描自有动态：%w", err)
		}
		for _, dynamic := range dynamics {
			if dynamic.CommentType == 0 {
				// 缺类型时只尝试动态自己的标识，避免把引用对象当成自己的评论区。
				dynamic.CommentID = ""
			}
			if target, ok := dynamicTarget(dynamic); ok {
				targets = append(targets, target)
			}
		}
		if next == "" {
			break
		}
		if _, repeated := dynamicPages[next]; repeated {
			return nil, errors.New("自有动态目录分页游标重复")
		}
		dynamicPages[next] = struct{}{}
		offset = next
	}
	return mergeTargets(targets, nil), nil
}

func (s *OwnedSource) discoverRoots(ctx context.Context, target Target) error {
	pn := max(1, s.inventory[target])
	page, err := s.reader.fetchPage(ctx, s.cookie, target, "", pn)
	if err != nil {
		return err
	}
	s.rememberRoots(target, page.Replies)
	if len(page.Replies) < pageSize || (page.Count > 0 && pn*pageSize >= page.Count) {
		s.inventory[target] = 1
	} else {
		s.inventory[target] = pn + 1
	}
	return nil
}

func (s *OwnedSource) rememberRoots(target Target, replies []apiReply) {
	roots := s.roots[target]
	for _, item := range replies {
		id := string(item.Rpid)
		if (item.Rcount > 0 || len(item.Replies) > 0) && positiveID.MatchString(id) && !slices.Contains(roots, id) {
			roots = append(roots, id)
		}
	}
	s.roots[target] = roots
}

func (s *OwnedSource) pollStream(ctx context.Context, target Target, root string, ingest func(context.Context, event.Event) error) error {
	key := targetKey(target)
	if root != "" {
		key += ":root:" + root
	}
	var legacyErr error
	if !s.legacyAt.IsZero() {
		legacyErr = s.pollRange(ctx, target, root, "asset-recovery:"+key, s.legacyAt, s.baseline, ingest)
	}
	return errors.Join(legacyErr, s.pollRange(ctx, target, root, "asset:"+key, s.baseline, time.Time{}, ingest))
}

func (s *OwnedSource) pollRange(ctx context.Context, target Target, root, key string, floor, ceiling time.Time, ingest func(context.Context, event.Event) error) error {
	record, ok, err := s.store.LoadCursor(ctx, s.account, coreevent.ChannelComment, key)
	if err != nil {
		return err
	}
	if !ok || record.CursorTime == nil {
		record = channel.CursorRecord{AccountID: s.account, Channel: coreevent.ChannelComment, TargetKey: key,
			Initialized: true, CursorTime: &floor}
	}
	if !ceiling.IsZero() && record.CursorTime.After(ceiling) {
		return nil
	}
	oldAt, oldID := record.CursorTime.Unix(), record.CursorSeq
	complete := false
	first, errPage := s.reader.fetchPage(ctx, s.cookie, target, root, 1)
	if errPage != nil {
		return errPage
	}
	pages := max(1, (first.Count+pageSize-1)/pageSize)
	if first.Count == 0 && len(first.Replies) >= pageSize {
		return fmt.Errorf("评论页缺少总数：%s", key)
	}
	pn, step := 1, 1
	if root != "" {
		pn, step = pages, -1
	}
	scan := s.scans[key]
	if scan != nil && scan.baseTime == oldAt && scan.baseID == oldID && scan.count == first.Count {
		previous, pageErr := s.reader.fetchPage(ctx, s.cookie, target, root, scan.nextPage-step)
		if pageErr != nil {
			return pageErr
		}
		if previous.Count == scan.count && sameReplyPage(scan.previous, previous.Replies) {
			pn = scan.nextPage
		} else {
			scan = nil
		}
	} else {
		scan = nil
	}
	if scan == nil {
		scan = &ownedScan{baseTime: oldAt, baseID: oldID, count: first.Count}
	}
	for scanned := 0; scanned < ownedPageBudget && pn >= 1 && pn <= pages; scanned, pn = scanned+1, pn+step {
		page := first
		if pn != 1 {
			page, errPage = s.reader.fetchPage(ctx, s.cookie, target, root, pn)
			if errPage != nil {
				return errPage
			}
		}
		if page.Count != first.Count || (len(page.Replies) == 0 && first.Count > 0) {
			delete(s.scans, key)
			return fmt.Errorf("评论分页在采集中发生变化：%s", key)
		}
		if root == "" {
			s.rememberRoots(target, page.Replies)
		}
		pageReached := false
		for _, item := range page.Replies {
			id := string(item.Rpid)
			if item.Ctime <= 0 || !positiveID.MatchString(id) {
				return fmt.Errorf("评论缺少可核对的时间或标识：%s", key)
			}
			if atOrBefore(item.Ctime, id, oldAt, oldID) || item.Ctime <= floor.Unix() {
				pageReached = true
				continue
			}
			if !ceiling.IsZero() && item.Ctime > ceiling.Unix() {
				continue
			}
			scan.items = append(scan.items, item)
		}
		scan.nextPage, scan.previous = pn+step, page.Replies
		if pageReached || (root == "" && pn == pages) || (root != "" && pn == 1) {
			complete = true
			break
		}
	}
	record.UpdatedAt = s.now().UTC()
	slices.SortFunc(scan.items, func(a, b apiReply) int {
		if a.Ctime == b.Ctime {
			return compareDecimal(string(a.Rpid), string(b.Rpid))
		}
		if a.Ctime < b.Ctime {
			return -1
		}
		return 1
	})
	if !complete {
		// 保留连续水位，避免中间页还未获取时把已看到的新评论当作完整批次。
		record.PendingFromSeq, record.GapReason = "1", "asset_comment_page_limit"
		if len(scan.items) > 0 {
			record.PendingFromSeq = string(scan.items[len(scan.items)-1].Rpid)
		}
		s.scans[key] = scan
		return s.store.SaveCursor(ctx, record)
	}
	delete(s.scans, key)
	at, seq := oldAt, oldID
	for _, item := range scan.items[:min(len(scan.items), ownedReplyChecks)] {
		at, seq = item.Ctime, string(item.Rpid)
		incoming, keep, normalizeErr := s.reader.normalizeReply(target, item, "poll", false)
		if normalizeErr != nil {
			return normalizeErr
		}
		if !keep {
			continue
		}
		var metadata map[string]any
		if err := json.Unmarshal(incoming.Meta, &metadata); err != nil {
			return err
		}
		reply, outbound := s.client.CheckCommentReply(ctx, s.account, bili.MsgfeedItem{
			BusinessID: target.Type, SubjectID: target.OID, SourceID: incoming.ReplyTo,
			RootID: root, UserMID: incoming.FromID,
		})
		metadata["source"], metadata["recv_actor"], metadata["feed"] = "bili-owned-assets", s.account, "owned"
		metadata["oid"], metadata["parent"], metadata["root"] = target.OID, incoming.ReplyTo, root
		metadata["collect_mode"], metadata["post_baseline"], metadata["read_status"] = "poll", "true", "unknown"
		metadata["remote_replied"], metadata["remote_outbound_id"] = reply, outbound
		metadata["cursor_snapshot"] = strconv.FormatInt(oldAt, 10) + ":" + oldID
		incoming.Meta, err = json.Marshal(metadata)
		if err != nil {
			return err
		}
		if err := ingest(ctx, incoming); err != nil {
			return err
		}
	}
	stamp := time.Unix(at, 0).UTC()
	if !ceiling.IsZero() && len(scan.items) <= ownedReplyChecks {
		stamp, seq = ceiling.Add(time.Second), ""
	}
	record.CursorTime, record.CursorSeq = &stamp, seq
	record.PendingFromSeq, record.GapReason = "", ""
	return s.store.SaveCursor(ctx, record)
}

func sameReplyPage(a, b []apiReply) bool {
	return slices.EqualFunc(a, b, func(x, y apiReply) bool { return x.Rpid == y.Rpid })
}
