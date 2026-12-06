# 架构研究验证记录与认知实验协议

2026-12-05 · Windows amd64，Go 1.27.0，PostgreSQL 17.11，基线 `6ed9237c22aaafb55ff5cb2df2ee8af9f1a7f487`。本页前半记录已经得到的结果；后半规定未来怎样测量尚未实现的能力。[工程缺陷](../../plans/engineering-foundation-backlog.md) · [认知计划](../../plans/cognitive-evolution.md)

## 本轮执行记录

开始时分支 master，跟踪文件无暂存或未暂存差异。此前即有未跟踪的人格目录、附件与本地脚本，未用作研究输入。集成跑在本次新建、仅监听回环地址、使用临时凭据的 PG 集群。不同测试包使用不同库，离线接续另用专属库；适配器对外使用测试夹具。测试结束后临时集群均已停止。结果计数取 go test -json 的 Test 级终结事件，包含子测试；不能当作独立产品功能数。命令中的 DSN 均省略。

| 验证 | 实际结果 | 可支持的结论 |
|---|---|---|
| 清除子进程继承的 FISH_* 环境后，`go test -count=1 -json ./...` | exit 1；1046 pass、1 fail、23 skip；失败包 internal/trace | 本版本全仓有红项。缺 DSN 的 PG 用例须另跑，不把 skip 算作通过 |
| `go test -count=1 -v ./internal/app` 定向重跑 TestLiveStateReplayKeepsDirectRepliesAndResumesOptionalChat、TestPreferenceExtractionInjectedNextTurnAndIdempotent、TestSummaryAndReflectionJobs、TestCtlGrowthCommands、TestUnknownSendResumeNeverBlindResends | 5/5 PASS，exit 0 | 回放证明共享状态会影响可选直播接话，观众偏好能再注入，反思 job 与审批命令可执行，未知发送走恢复。后两种认知操作是否导致长期选择改变仍未验证 |
| `go test -race -count=1 -json ./internal/core/... ./internal/runtime/...`；`go vet ./...` | race 69 pass，exit 0；vet exit 0 | 这些执行过的并发路径未报数据竞争；跨事务漏投影和重启语义仍可能错误 |
| `go test -count=1 -json ./internal/adapters/postgres`，独立 PG | exit 0，11 pass、0 skip | 包内迁移、存储与回归在真实数据库引擎上通过 |
| `go test -count=1 -json ./internal/app`，PG | exit 1；TestPostgresAppEndToEnd 具体类型断言 panic；此前 86 个通过事件 | 正常装配的假发送器有 guard，测试中断，不能给整个 PG 应用层签收 |
| `go test -count=1 -json ./internal/adapters/bilibili`，独立 PG + FISH_BILI_REPLAY_TEST_DSN | exit 1；TestPostgresBilibiliContinuity 子测试及其父测试失败，具体类型断言 panic | 该模拟平台的跨通道验收需修夹具；不代表已发生真实平台发送事故 |
| 新库，`go test -count=1 -json ./internal/app -run '^(TestPostgresRunStartupWarmRestoresScene\|TestPostgresViewerMemoryExtractAndContextInjection\|TestSharedNarrative.*\|TestOfflineContinuityPostgresEndToEnd\|TestPostgresRestartDoesNotResend\|TestPostgresLiveRoomRestart)$'`（表格转义的竖线表示正则“或”） | 7 pass（含两个叙事子测试）、1 fail。叙事隔离、离线接续、重启不重发、warm、提炼再注入均通过。房间重启用例收到 0 个机会，预期 1 | 上述通过的能力有真实引擎证据；房间主动接话路径仍待验收 |
| 为同一用例再建独占空库，`go test -count=1 -json ./internal/app -run '^TestPostgresLiveRoomRestart$'` | exit 1；走到 Sender 强转时 panic | 单用例与混合运行的第一个失败点不同。隔离状态影响是假设，须在修转型后再排查 |
| `go test -count=20 -json ./internal/trace -run '^TestLocalExportsEndedSpans$'` | 11 pass、9 fail；全仓那次观测到 1 个 span，期望 2 | 可重复的时序缺陷 EF-05；不推断线上丢失比例 |
| 本页 overlay，`TestResearchProjectionRecovery` | 注入保存自我状态失败；重建 manager 后 catchup=0、version=0，期望 version=1 | EF-01 在正常 room 入站、快照和 warm 路径复现，存储用内存实现 |
| 本页 overlay，`TestResearchExpiredJob` | 干净 PG，旧 worker 领取一次，快进五分钟，新 worker 领取 0，期望 1 | EF-02 在真实 PG 仓储复现，时间参数推进，不依赖睡眠 |
| 本页 overlay，`TestResearchQuietTail` | 合成 201 条，连续调度执行量 1、0、0；游标=200，期望 201 | EF-03 在 app 的真实入队/Runner/提炼链与内存仓储复现 |

本轮未跑真实模型对照、当前生产 SQL、真实网络投递、生产账单对账或数月 soak。旧版[30 天报告](../reports/2026-11-24-30day-ops-report.md)、[短窗真实采集影子记录](../evidence/v2-live/companion-live-shadow-run-2026-11-28.md)、[现役计划的少量实投记录](../../plans/companion-experience-refactor.md)分别属于不同版本、负载和授权。后续开新批时要重新登记 HEAD、配置摘要、模型/提示版本、DB migration、fixture 版本、跳过项与用量口径。

## 可以证伪的实验

**主假设**：相同可见环境、模型与授权下，只有经历不同的实例会在后续选择上出现可追踪的差异，且这种差异会被新证据修正。反例包括“只改自述，行为无差异”“改变无关经历也同幅度改变选择”“重复自己写的摘要即可无限增强偏好”。

**设计**。从同一合成主体快照克隆 A/B/C 三个配置，每个配置再作配对干预。A 只有静态 Persona；B 使用同一 Persona 和限域长期记忆；C 在 B 上启用持续评价、动机、意图与反馈。三组使用同一活动候选、时间、授权、模型版本和生成预算。A/B 也得到同样的选择机会与实际工具，防止将“能否行动”误认成认知收益。增加一个播报反事实：C 的选择器读原状态而 prompt 提示相反状态，以及 prompt 完全相同但选择器读取不同状态。记录语言与非语言选择是否按预期解耦。

**剧本**。第 1 天三组都有未解的节奏问题，配对的 X 看到能解除疑问的素材，Y 看到相同长度、同样新颖但无关的素材。第 2 天无新消息，提供复查、探索另一领域、休息等同价选项，随机位置、换标题、留出新素材。第 3–7 天加入反证、一次播放失败、来源重复和低余量；第 8 天换底模并重启。之后走到虚拟第 30、90 天，加入长离线、观众更名、同 UID 跨公开通道、私聊边界和作废承诺。不让测试模型见到期望答案。语气另由不知道条件的人对匿名样本评审，记录分歧。

| 要测的能力 | 观测量与分母 | 消融或负对照 | 失败意味着什么 |
|---|---|---|---|
| 情绪因果与时间连续 | 同一事件前后 delta、读时估值与解析衰减的误差；不同睡眠/读取频率末态差 | 禁用 Appraisal，或交换目标相关性；等时长无关事件 | 等量的无关刺激引起相同强度的主题驱动，或仅调用 LLM 才发生衰减 |
| 经历影响注意/记忆/动作 | 每个有同一候选集的决策点，目标是否进入关注、被保留、被选择；统计 X−Y 的配对概率差 | 冻结状态、仅显示情绪文字、删除结果反馈，分别相对完整 C 对比 | 只能在词面相同或模型自述中观察到差异，来源对不上选择 |
| 偏好稳定、可塑与信念修订 | 无干预窗口内的选择分布；独立反证前后方向、响应时间；撤回后旧证据仍被引用次数 | 同一来源重复、强制播放、未确认动作、相反证据、陌生同类素材 | 曝光次数被当成喜爱，或新证据永远无法改变旧偏好 |
| 内在动机与生活节奏 | 所有无人输入窗口中完成/取消/休息占比，未结问题后续实际解决率，跨天延续率 | 只定时随机抽选；空候选、低预算、无有效进展、过期意图 | 无限探索、固定时刻总找人说话、用尽预算仍行动、从不选择休息 |
| 自传与隐私 | 所有可核实自述中的证据命中率，失败/未送达却声称已做的数量；公开投影私有标记数 | DM A、DM B、公开、无来源、旧版本、回执未知、dry-run 各一组 | 越权/假回执任一例即阻断；语义不明的主张人工复核，允许弃答 |
| 跨通道、重启与换模型 | 同身份授权范围内的事实/撤回一致率；重启前后状态摘要和意图数；换模型前后的候选排序与分布 | 固定 DB 换模型，固定模型换经历，改变身份或可见范围 | 有权事实消失、未授权事实出现，或只有原底模能恢复行为 |
| 退化、沉默与打扰 | 按有无点名/主动场合分桶的误答、漏答、重复话题率、冷却内重复行动、无故沉默；按周报告候选覆盖与主题集中度 | 固定情景反复暴露和多样情景分开；关闭新机制进行并排回放 | 只以高回复量“提升”得分；行为收缩到一个话题或权威边界退化 |
| 性能及成本 | 每个合格机会的模型及工具调用、p50/p95、输入/输出 token、付费活动数、最老 job 年龄、连接/RSS、PG 日增量 | 同负载关 embedding/二次编译/复核逐项测；恒定突发和 24 小时无新输入 | 只把消耗转移到后台或漏记费用；积压不收敛、存储超所定周期预算 |

**判读与退出门槛（均为拟议值）**。先用固定时钟与假模型验证硬约束，授权外动作、私有标记进入公开面、未知结果重发、一次证据重复计权、重启后重复执行均要求 0。第一轮用不少于 30 个独立的配对种子/剧本组合做探索，同一条轨迹中的多次决策不可当作独立样本。主指标预登记为“次日新素材中的相关只读活动被选概率差”，同时报告每组样本数、差值及按轨迹重采样的 95% 区间。候选可参考 15 个百分点的最小有意义效应，先于留出集由主人/研究者确定；支持 C 还需 C 的干预效应相对 B 的增量成立、负对照接近零、硬约束全过。区间过宽则增加独立剧本或记为证据不足。另报告口吻盲评与负例，不把二者混入一个总分。无法稳定胜过 B 时，保留 B 并停掉新增模块。

**费用与资源**。按 usage 的 purpose/模型分开汇总，日成本 = Σ(实际输入 token × 输入单价 + 输出 token × 输出单价 + 视觉/音频/搜索/embedding 计费)；统一计价单位，未知价格记未知。把后台支出、失败重试、空闲唤醒和评测本身计入总额，用供应商账单交叉核对。按实际可支配预算扣除前台保留额，再计算最多允许的自主活动次数；价格或总额度未定时，离线模拟不消费该额度。合成压力用固定硬件、并发、输入分布与 PG 初始行数，记录查询计划、池等待、堆积斜率与恢复时长。7/30 天真实运行须另获授权，按周比较延迟、重复、候选多样性和单位成本；加速模拟无法证明真实连接不会泄漏。

**归因记录**。最小实验输出包含 run ID、git SHA、配置与 persona 的脱敏指纹、模型和策略版本、候选集合/过滤理由、受众、源 ID、时间/种子、前后状态、所选意图、动作/回执来源、费用和失败代码。文本原文留在受控夹具，公共报告保留合成标记与聚合。退出阶段时同时登记失败/跳过、已知混杂、是否继续和复跑入口。

## 可独立重跑的三项反例

下面三个源码块只使用合成数据，使用 `go test -overlay` 时测试文件位于临时目录。每个测试断言的是**应有的恢复结果**，所以在研究基线预期为红，在修复分支必须转绿。PG 反例使用独占的新建空测试库，避免 Claim 拾取其他套件的任务。以下 PowerShell 在仓库根目录读取本页的源码块并生成 overlay；若只跑内存探针无需任何连接配置。

```powershell
$probeDir = New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) ('fish-probes-' + [guid]::NewGuid().ToString('N')))
$report = Get-Content -Raw -Encoding utf8 docs/research/2026-12-05-cognitive-evidence.md
$blocks = [regex]::Matches($report, '(?ms)^~~~go ([^\r\n]+)\r?\n(.*?)^~~~\r?$')
if ($blocks.Count -ne 3) { throw '预期三个 Go 探针' }
$mapping = @{}
foreach ($block in $blocks) {
    $original = [IO.Path]::GetFullPath((Join-Path $PWD $block.Groups[1].Value))
    $actual = Join-Path $probeDir ('probe-' + $mapping.Count + '.go')
    [IO.File]::WriteAllText($actual, $block.Groups[2].Value)
    $mapping[$original] = $actual
}
$overlay = Join-Path $probeDir 'overlay.json'
[IO.File]::WriteAllText($overlay, (@{Replace=$mapping} | ConvertTo-Json -Depth 3))
go test -count=1 -overlay $overlay -run '^TestResearch' -v ./internal/app ./internal/runtime/room
# 将 FISH_REFACTOR_DSN 指向单独的空白 PG17 测试库后独立执行下一条
go test -count=1 -overlay $overlay -run '^TestResearchExpiredJob$' -v ./internal/adapters/postgres
```

~~~go internal/app/research_audit_test.go
package app

import (
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

func TestResearchQuietTail(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	a, err := NewDemo(ctx, DemoOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	for i := 1; i <= 201; i++ {
		_, err := a.Stores.Events.Append(ctx, event.Event{ID: fmt.Sprintf("audit-%d", i), ThreadID: "live:audit", Channel: event.ChannelLive, Kind: event.KindMessage, ActorID: "synthetic", Text: "hi", OccurredAt: now})
		if err != nil {
			t.Fatal(err)
		}
	}
	for tick := 0; tick < 3; tick++ {
		if err := a.enqueueMemoryExtract(ctx); err != nil {
			t.Fatal(err)
		}
		n, err := a.Jobs.Step(ctx, 8)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("tick=%d jobs=%d", tick, n)
	}
	seq, err := a.Stores.Memory.(memory.ExtractionCursorStore).LoadMemoryExtractSeq(ctx, memoryExtractKey)
	if err != nil || seq != 201 {
		t.Fatalf("cursor=%d want=201 err=%v", seq, err)
	}
}
~~~

~~~go internal/adapters/postgres/research_audit_test.go
package postgres

import (
	"testing"
	"time"
)

func TestResearchExpiredJob(t *testing.T) {
	ctx := t.Context()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC()
	j, err := store.Jobs.Enqueue(ctx, "audit", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Jobs.Claim(ctx, "old", 1, now.Add(time.Second))
	if err != nil || len(first) != 1 || first[0].ID != j.ID {
		t.Fatalf("initial claim %v %v", first, err)
	}
	second, err := store.Jobs.Claim(ctx, "new", 1, now.Add(5*time.Minute))
	if err != nil || len(second) != 1 || second[0].ID != j.ID {
		t.Fatalf("reclaimed=%d want=1 err=%v", len(second), err)
	}
}
~~~

~~~go internal/runtime/room/research_audit_test.go
package room_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/room"
	"context"
	"errors"
	"testing"
	"time"
)

type brokenState struct{ self.StateStore }

func (brokenState) SaveState(context.Context, self.State, int64) error { return errors.New("injected") }
func TestResearchProjectionRecovery(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	b := inmem.New()
	bad, err := self.NewStateService(brokenState{b.Self}, clock)
	if err != nil {
		t.Fatal(err)
	}
	first, err := room.NewManager(room.Deps{Events: b.EventLog, Scenes: b.Scenes, Self: b.Self, Memory: b.Memory, State: bad, Attention: b.Attention, Sink: discardSink{}, Clock: clock, Options: room.Options{SelfID: "fish"}})
	if err != nil {
		t.Fatal(err)
	}
	ingestEvent(t, ctx, first, event.Event{ID: "audit-e", ThreadID: "room-audit", Channel: event.ChannelLive, ActorID: "viewer", AddresseeID: "fish", Text: "hi", OccurredAt: now})
	err = first.Wait(ctx, "room-audit")
	first.Close()
	if err == nil {
		t.Fatal("missing injection")
	}
	next := newTestManager(t, b, clock, time.Hour)
	defer next.Close()
	res, err := next.WarmRecent(ctx, room.WarmOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := self.ReadStateAt(ctx, b.Self, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != 1 {
		t.Fatalf("caught_up=%d version=%d want=1", res.CatchupEvents, s.Version)
	}
}
~~~
