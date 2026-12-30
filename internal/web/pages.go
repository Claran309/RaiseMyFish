package web

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"

	"RaiseMyFish/internal/runtime/shadowcog"
)

//go:embed static/styles.css
var embeddedStylesCSS string

//go:embed static/app.js
var embeddedAppJS string

//go:embed static/pages_runtime.js
var embeddedPagesRuntimeJS string

//go:embed static/pages_ops.js
var embeddedPagesOpsJS string

type pageMeta struct {
	Kind     pageKind
	Title    string
	Subtitle string
}

var pageCatalog = map[pageKind]pageMeta{
	pageOverview:  {Kind: pageOverview, Title: "概览与直播运行", Subtitle: "当前房间、投递状态、看播视觉/ASR 健康与 LLM 用量"},
	pageScenes:    {Kind: pageScenes, Title: "场景与会话", Subtitle: "所有活跃直播间与会话线程，一键直达消息、动作、记忆与临时注入"},
	pageMessages:  {Kind: pageMessages, Title: "消息流", Subtitle: "按场景、通道、可见范围和观众筛选入站与外发事件"},
	pageActions:   {Kind: pageActions, Title: "动作账本", Subtitle: "最近 50 条动作，区分正式回执、模拟回执、当前待审与结果待确认"},
	pageWhy:       {Kind: pageWhy, Title: "为什么这样回复", Subtitle: "基于 ContextSnapshot 核对触发原话、临时注入、记忆来源与平台回执"},
	pageApprovals: {Kind: pageApprovals, Title: "回复审批", Subtitle: "分开处理当前待审批与历史待审回复"},
	pageGrowth:    {Kind: pageGrowth, Title: "成长审批", Subtitle: "审核自我成长候选及其账本证据"},
	pageMemory:    {Kind: pageMemory, Title: "长期记忆与观众档案", Subtitle: "搜索、分页、来源证据查看与带审计的单条归档（查询层强制公私隔离）"},
	pageKnowledge: {Kind: pageKnowledge, Title: "梗库管理", Subtitle: "按 fish-knowledge/v1 格式浏览、校验、编辑并热重载知识文件"},
	pageSelf:      {Kind: pageSelf, Title: "自我状态", Subtitle: "七维内在状态、在场区间历史与最新共享自述"},
	pageLogs:      {Kind: pageLogs, Title: "审计日志", Subtitle: "所有运维操作、审批、归档、梗库变更与临时注入的可追溯日志"},
	pageAccounts:  {Kind: pageAccounts, Title: "账号与通道", Subtitle: "按通道独立切换关闭/仅采集/自动回复，并分离展示通道健康与账号凭据状态（绝不泄露凭据原文）"},
	pageOperator:  {Kind: pageOperator, Title: "主人控制与临时注入", Subtitle: "暂停恢复、模式切换、场景级临时注入、账本问答与离线缺口解释"},
}

type navGroup struct {
	Label string
	Items []navItem
}

type navItem struct {
	Kind  pageKind
	Href  string
	Label string
	Badge string
}

var navGroups = []navGroup{
	{
		Label: "运行与监控",
		Items: []navItem{
			{Kind: pageOverview, Href: "/", Label: "概览"},
			{Kind: pageScenes, Href: "/scenes", Label: "场景与会话"},
			{Kind: pageAccounts, Href: "/accounts", Label: "账号与通道"},
		},
	},
	{
		Label: "对话与追溯",
		Items: []navItem{
			{Kind: pageMessages, Href: "/messages", Label: "消息流"},
			{Kind: pageActions, Href: "/actions", Label: "动作账本"},
			{Kind: pageWhy, Href: "/why", Label: "为什么这样回复"},
		},
	},
	{
		Label: "审批与控制",
		Items: []navItem{
			{Kind: pageApprovals, Href: "/approvals", Label: "回复审批", Badge: "nav-approvals-badge"},
			{Kind: pageGrowth, Href: "/growth", Label: "成长审批"},
			{Kind: pageOperator, Href: "/operator", Label: "主人控制"},
		},
	},
	{
		Label: "记忆与知识",
		Items: []navItem{
			{Kind: pageMemory, Href: "/memory", Label: "长期记忆与档案"},
			{Kind: pageKnowledge, Href: "/knowledge", Label: "梗库管理"},
			{Kind: pageSelf, Href: "/self", Label: "自我状态"},
			{Kind: pageLogs, Href: "/logs", Label: "审计日志"},
		},
	},
}

func renderNav(active pageKind) string {
	var b strings.Builder
	for _, g := range navGroups {
		b.WriteString(`<div class="nav-group"><div class="nav-group-label">`)
		b.WriteString(html.EscapeString(g.Label))
		b.WriteString(`</div>`)
		for _, item := range g.Items {
			current := ""
			if item.Kind == active {
				current = ` aria-current="page"`
			}
			b.WriteString(`<a class="nav-link" href="`)
			b.WriteString(item.Href)
			b.WriteString(`"`)
			b.WriteString(current)
			b.WriteString(`><span>`)
			b.WriteString(html.EscapeString(item.Label))
			b.WriteString(`</span>`)
			if item.Badge != "" {
				b.WriteString(`<span class="nav-badge" id="`)
				b.WriteString(item.Badge)
				b.WriteString(`" hidden>0</span>`)
			}
			b.WriteString(`</a>`)
		}
		b.WriteString(`</div>`)
	}
	return b.String()
}

func renderOverviewBody() string {
	return `
<div id="ov-error-slot"></div>
<section aria-label="影子认知只读状态"><strong>影子认知</strong> <span id="shadow-progress">需主人登录</span></section>
<section><strong>影子巩固</strong> <span id="shadow-consolidation">需主人登录</span></section>
<script>
fetch('/api/shadow/consolidation',{cache:'no-store'}).then(r=>r.ok?r.json():null).then(s=>{
 if(s) document.getElementById('shadow-consolidation').textContent=(s.enabled?'运行中':'已关闭')+
 ' · 成功 '+s.success+' · 失败 '+s.failures+' · 未结算 '+s.pending+' · 已用 Token '+s.used_tokens
}).catch(()=>{})
fetch('/api/shadow/status',{cache:'no-store'}).then(r=>r.ok?r.json():null).then(s=>{
 if(s) document.getElementById('shadow-progress').textContent=s.enabled?
 '安全进度 '+s.safe_seq+' / '+s.fast_seq+' · 死信 '+s.dead_jobs+(s.sequence_alert?' · 序列异常':'')+(s.failed?' · 消费失败':''):'已关闭'
}).catch(()=>{})
</script>
<section class="hero-banner" id="ov-hero" aria-label="直播与投递总览">
  <div>
    <div class="muted">当前房间 / 直播流</div>
    <div class="row" style="margin-top:2px">
      <strong id="ov-room" class="mono" style="font-size:20px">加载中…</strong>
      <div id="ov-hero-badges" class="row"></div>
    </div>
    <div class="hero-meta">
      <span>排查入口：</span>
      <a href="/approvals">回复审批</a> ·
      <a href="/actions?status=unknown">结果待确认</a> ·
      <a href="/actions">动作账本</a> ·
      <a href="/why">为什么这样回复</a> ·
      <a href="/accounts">账号健康</a> ·
      <a href="/operator">临时注入</a> ·
      <a href="/logs">审计日志</a>
    </div>
  </div>
  <div class="hero-actions">
    <button class="btn btn-warn" type="button" id="ov-pause-toggle">暂停回复</button>
    <button class="btn btn-soft" type="button" id="ov-watch-toggle">启动看直播</button>
    <a class="btn" href="/operator">主人控制</a>
    <button class="btn btn-danger" type="button" id="ov-shutdown-btn">关闭 fishd</button>
  </div>
</section>

<div class="grid-2">
  <section class="card" aria-label="看播与在场">
    <div class="card-header">
      <div>
        <h2 class="card-title">看播与在场</h2>
        <p class="card-desc">视觉与语音识别（ASR）各自状态、最近成功/失败时间与下次尝试。</p>
      </div>
      <div class="row">
        <span class="badge badge-info" id="ov-watch-state">加载中</span>
        <button class="btn btn-sm btn-soft" type="button" id="ov-watch-card-toggle">启动看直播</button>
      </div>
    </div>
    <div class="kv-grid">
      <div class="kv-item" data-watch-modality="vision">视觉</div>
      <div class="kv-item" data-watch-modality="asr">语音识别（ASR）</div>
      <div class="kv-item"><div class="kv-key">最近成功时间</div><div class="kv-val mono" id="ov-watch-success">—</div></div>
      <div class="kv-item"><div class="kv-key">最近失败时间</div><div class="kv-val mono" id="ov-watch-failure">—</div></div>
      <div class="kv-item"><div class="kv-key">下次尝试</div><div class="kv-val mono" id="ov-watch-next">—</div></div>
      <div class="kv-item"><div class="kv-key">连续失败次数</div><div class="kv-val num" id="ov-watch-fails">0</div></div>
    </div>
    <div class="alert alert-danger" id="ov-watch-error-box" style="margin-top:10px;margin-bottom:0" hidden></div>
    <div style="margin-top:12px">
      <div class="muted" style="margin-bottom:4px">最近看播观察</div>
      <div id="ov-recent-obs"></div>
    </div>
  </section>

  <section class="card" aria-label="投递状态">
    <div class="card-header">
      <div>
        <h2 class="card-title">投递状态与队列健康</h2>
        <p class="card-desc">区分真实平台确认、模拟确认、当前待审、历史待审、重试与过期机会。</p>
      </div>
    </div>
    <div class="grid-2" style="gap:10px">
      <div class="kv-item"><div class="kv-key">当前待审批 / 历史待审</div><div class="kv-val num"><span id="ov-pending-cur">0</span> / <span id="ov-pending-hist">0</span></div></div>
      <div class="kv-item"><div class="kv-key">真实确认 / 模拟确认</div><div class="kv-val num"><span id="ov-acked-real">0</span> / <span id="ov-acked-dry">0</span></div></div>
      <div class="kv-item"><div class="kv-key">分渠道已确认（直播/私信/评论）</div><div class="kv-val num"><span id="ov-ch-live">0</span> / <span id="ov-ch-dm">0</span> / <span id="ov-ch-comment">0</span></div></div>
      <div class="kv-item"><div class="kv-key">队列深度 / 重试等待</div><div class="kv-val num"><span id="ov-queue">0</span> / <span id="ov-retry-cnt">0</span></div></div>
      <div class="kv-item"><div class="kv-key">结果待确认 / 死信失败</div><div class="kv-val num"><span id="ov-unknown-cnt">0</span> / <span id="ov-dead-cnt">0</span></div></div>
      <div class="kv-item"><div class="kv-key">过期机会</div><div class="kv-val num" id="ov-expired-cnt">0</div></div>
      <div class="kv-item" style="grid-column:1 / -1"><div class="kv-key">未发送原因分布</div><div class="kv-val mono" id="ov-non-delivery-reasons">暂无</div></div>
    </div>
  </section>
</div>

<section class="card" aria-label="模型用量与费用区分">
  <div class="card-header">
    <div>
      <h2 class="card-title">模型用量与账单区分</h2>
      <p class="card-desc">严格区分已记录用量（持久化）、估算金额（本地报价）和供应商实际账单，未知值绝不伪装为零。</p>
    </div>
    <button class="btn btn-sm" type="button" id="ov-toggle-usage-detail">查看调用明细</button>
  </div>
  <div class="grid-3">
    <div class="kpi-card">
      <div class="kpi-label">已记录用量（持久化）</div>
      <div class="kv-grid" style="grid-template-columns:1fr 1fr 1fr;gap:8px;margin-top:6px">
        <div><div class="muted">输入</div><div class="mono" style="font-weight:700" id="overview-input">—</div></div>
        <div><div class="muted">缓存</div><div class="mono" style="font-weight:700" id="overview-cached">—</div></div>
        <div><div class="muted">输出</div><div class="mono" style="font-weight:700" id="overview-output">—</div></div>
      </div>
      <div class="kpi-sub" id="overview-calls">—</div>
      <div class="kpi-sub" id="overview-categories">—</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label">估算金额（本地报价）</div>
      <div class="kpi-value" id="overview-estimate">—</div>
      <div class="kpi-sub" id="overview-estimate-note">按本地单价估算，不代表实际扣费。</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label">供应商实际账单</div>
      <div class="kpi-value" id="overview-provider-billing">未接入</div>
      <div class="kpi-sub" id="overview-provider-note">尚无供应商实际账单数据源，以供应商控制台账单为准。</div>
    </div>
  </div>
</section>

<section class="card" id="routing-tiers-summary" aria-label="双档路由与缓存命中率">
  <div class="card-header">
    <div>
      <h2 class="card-title">双档路由与缓存命中率</h2>
      <p class="card-desc">Fast / Strong 固定前缀档位延迟（P50/P95）、工具触发与有效命中率、无进展熔断、Prompt Cache 命中率及降级次数（未知不伪造为 0）。</p>
    </div>
  </div>
  <div class="grid-2">
    <div class="kpi-card">
      <div class="kpi-label">Fast 档（轻检索 / 高速）</div>
      <div class="kpi-sub mono" id="routing-tier-fast">加载中…</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label">Strong 档（完整只读检索）</div>
      <div class="kpi-sub mono" id="routing-tier-strong">加载中…</div>
    </div>
  </div>
  <div class="kpi-card"><div class="kpi-label">API 余额与计费状态</div>
    <div class="kpi-sub mono" id="billing-status">未知</div>
  </div>
  <script>
  fetch('/api/status',{cache:'no-store'}).then(r=>r.ok?r.json():null).then(s=>{
    if(s && s.billing){
      const b=s.billing;
      const state={available:'可用',insufficient:'余额不足',unsupported:'不支持余额查询',unknown:'未知'};
      document.getElementById('billing-status').textContent=[state[b.status]||'未知',
        b.balance ? b.balance+' '+b.currency : '', b.http_402?'HTTP 402 告警':'',
        b.checked_at && !b.checked_at.startsWith('0001')?'最近探测 '+new Date(b.checked_at).toLocaleString():'尚未探测'].filter(Boolean).join(' · ');
    }
    if(!s||!s.routing_tiers) return;
    const pct=v=>v==null?'未知':(v*100).toFixed(1)+'%';
    const cost=(v,cur)=>v==null?'未知':(cur||'CNY')+' '+v.toFixed(4);
    const fmt=t=>'轮次 '+t.turns+' · P50/P95 '+t.latency_p50_ms+'ms / '+t.latency_p95_ms+'ms · 工具触发 '+pct(t.tool_trigger_rate)+
      ' · 有效命中 '+pct(t.tool_effective_hit_rate)+' · 熔断 '+t.no_progress_trips+
      ' · 缓存命中 '+pct(t.prompt_cache_hit_rate)+' · 单轮成本 '+cost(t.avg_turn_token_cost,t.cost_currency)+' · 降级 '+t.degraded_count;
    if(s.routing_tiers.fast) document.getElementById('routing-tier-fast').textContent=fmt(s.routing_tiers.fast);
    if(s.routing_tiers.strong) document.getElementById('routing-tier-strong').textContent=fmt(s.routing_tiers.strong);
  }).catch(()=>{});
  </script>
</section>

<section class="card" id="ov-usage-detail-card" hidden>
  <div class="card-header">
    <div><h3 class="card-title">最近 LLM 调用明细（/api/usage）</h3></div>
    <select id="ov-usage-hours" class="select" style="width:160px">
      <option value="24" selected>最近 24 小时</option>
      <option value="168">最近 7 天</option>
      <option value="">全部记录</option>
    </select>
  </div>
  <div id="ov-usage-detail-body"></div>
</section>

<div id="ov-diag-slot"></div>
`
}

func renderLoginPage(nextPath string) string {
	nextPath = sanitizeNextPath(nextPath)
	return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>运维登录 · RaiseMyFish</title>
<style>` + embeddedStylesCSS + `
.login-shell {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px 16px;
  background: radial-gradient(circle at top left, #e6fffa 0%, #f3f6f9 55%, #eef2ff 100%);
}
.login-card {
  width: 100%;
  max-width: 420px;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-lg);
  box-shadow: var(--shadow-lg);
  padding: 28px 26px;
}
.login-brand {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 18px;
}
.login-brand h1 { margin: 0; font-size: 19px; }
</style>
</head>
<body>
<main class="login-shell">
  <section class="login-card" aria-label="运维访问登录">
    <div class="login-brand">
      <span class="brand-mark" aria-hidden="true">🐟</span>
      <div>
        <h1>RaiseMyFish 运维控制台</h1>
        <div class="muted">当前服务已启用访问 Token 鉴权</div>
      </div>
    </div>
    <div id="login-error" class="alert alert-danger" role="alert" hidden></div>
    <form id="login-form" class="stack" autocomplete="off">
      <input type="hidden" id="login-next" value="` + html.EscapeString(nextPath) + `">
      <div class="field">
        <label for="login-token">访问 Token（FISH_OPERATOR_TOKEN）</label>
        <input id="login-token" name="token" class="input mono" type="password" required autofocus placeholder="请输入运维访问 Token">
      </div>
      <button class="btn btn-primary" type="submit" id="login-submit" style="width:100%;padding:10px 14px">登录并进入面板</button>
    </form>
    <p class="muted" style="margin:14px 0 0">验证通过后将下发 <span class="mono">HttpOnly + SameSite=Strict</span> 会话凭据，仅用于当前浏览器访问；所有数据与写操作接口均受严格鉴权保护。</p>
  </section>
</main>
<script>
(function(){
  const form = document.getElementById("login-form");
  const tokenInput = document.getElementById("login-token");
  const nextInput = document.getElementById("login-next");
  const errBox = document.getElementById("login-error");
  const submitBtn = document.getElementById("login-submit");

  form.addEventListener("submit", async function(e){
    e.preventDefault();
    errBox.hidden = true;
    errBox.textContent = "";
    const token = tokenInput.value.trim();
    if (!token) {
      errBox.textContent = "请输入访问 Token。";
      errBox.hidden = false;
      return;
    }
    submitBtn.disabled = true;
    submitBtn.textContent = "正在验证…";
    try {
      const res = await fetch("/api/auth/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ token: token, next: nextInput.value || "/" })
      });
      const data = await res.json().catch(function(){ return {}; });
      if (!res.ok) {
        errBox.textContent = data.message || "访问 Token 不正确，请核对后重试。";
        errBox.hidden = false;
        submitBtn.disabled = false;
        submitBtn.textContent = "登录并进入面板";
        tokenInput.select();
        return;
      }
      window.location.assign(data.next || nextInput.value || "/");
    } catch (_) {
      errBox.textContent = "无法连接到服务，请检查 fishd 是否正在运行。";
      errBox.hidden = false;
      submitBtn.disabled = false;
      submitBtn.textContent = "登录并进入面板";
    }
  });
})();
</script>
</body>
</html>`
}

func renderPage(kind pageKind, tokenMode bool) string {
	meta, ok := pageCatalog[kind]
	if !ok {
		meta = pageCatalog[pageOverview]
	}
	body := `<div id="page-root"></div>`
	if kind == pageOverview {
		body = `<div id="page-root">` + renderOverviewBody() + `</div>`
	}
	boot := fmt.Sprintf(`(function(){
  const root = document.getElementById("page-root");
  const mount = window.FishPages && window.FishPages[%q];
  if (mount) mount(root);
})();`, string(kind))

	tokenAttr := "0"
	authControls := `<button class="btn btn-sm" type="button" id="topbar-token-btn">访问鉴权</button>`
	if tokenMode {
		tokenAttr = "1"
		authControls = `<button class="btn btn-sm" type="button" id="topbar-token-btn">切换 Token</button><button class="btn btn-sm btn-warn" type="button" id="topbar-logout-btn">退出登录</button>`
	}

	// 注意：公共脚本先于页面启动脚本加载；内联自 //go:embed static/*，支持带 Token 访问且零外部构建依赖。
	return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + html.EscapeString(meta.Title) + ` · RaiseMyFish 运维台</title>
<style>` + embeddedStylesCSS + `</style>
</head>
<body data-token-mode="` + tokenAttr + `">
<div class="app-shell">
  <div class="sidebar-backdrop" id="sidebar-backdrop"></div>
  <aside class="sidebar" id="app-sidebar" aria-label="主导航">
    <div class="sidebar-brand">
      <div class="brand-title">
        <span class="brand-mark" aria-hidden="true">🐟</span>
        <span>RaiseMyFish<span class="brand-sub">大肥鱼运维控制台</span></span>
      </div>
      <button class="nav-close-btn" type="button" id="nav-close-btn" aria-label="关闭导航菜单">✕</button>
    </div>
    <nav class="nav-scroll">` + renderNav(kind) + `</nav>
  </aside>
  <div class="main-col">
    <header class="topbar">
      <div class="topbar-left">
        <button class="menu-btn" type="button" id="menu-toggle-btn" aria-label="打开导航菜单" aria-expanded="false">☰</button>
        <div>
          <h1 class="page-heading">` + html.EscapeString(meta.Title) + `</h1>
          <p class="page-subtitle">` + html.EscapeString(meta.Subtitle) + `</p>
        </div>
      </div>
      <div class="topbar-right">
        <span id="topbar-runtime-pill" class="row"></span>
        <label class="checkbox-label" style="padding:0 4px"><input type="checkbox" id="topbar-auto-refresh"> 自动刷新</label>
        ` + authControls + `
        <button class="btn btn-sm btn-primary" type="button" id="topbar-refresh-btn">刷新</button>
      </div>
    </header>
    <main class="content-wrap">` + body + `</main>
  </div>
</div>

<div class="modal-backdrop" id="app-modal" role="dialog" aria-modal="true" aria-labelledby="modal-title" hidden>
  <div class="modal-panel">
    <div class="modal-head">
      <h3 id="modal-title"></h3>
      <button class="btn btn-sm" type="button" data-close-modal aria-label="关闭弹窗">✕</button>
    </div>
    <div class="modal-body" id="modal-body"></div>
    <div class="modal-foot" id="modal-foot"></div>
  </div>
</div>

<div class="toast-stack" id="toast-stack" aria-live="polite"></div>

<script>` + embeddedAppJS + "\n" + embeddedPagesRuntimeJS + "\n" + embeddedPagesOpsJS + "\n" + boot + `</script>
</body>
</html>`
}

// MountShadow 在启动 HTTP 服务之前注册，关闭时仍允许主人查看开关状态。
func (s *Server) MountShadow(worker *shadowcog.Consumer) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := strings.TrimSpace(s.deps.Token)
		if token == "" || !s.isTokenAuthorized(r, token) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/shadow/status":
			writeJSON(w, 200, worker.Status())
		case r.Method == http.MethodGet && r.URL.Path == "/api/shadow/compare":
			writeJSON(w, 200, worker.Compare())
		case r.Method == http.MethodPost && r.URL.Path == "/api/shadow/dead-jobs/retry":
			if !constantTimeEqual(r.Header.Get("Authorization"), "Bearer "+token) && !constantTimeEqual(r.Header.Get("X-Operator-Token"), token) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			var input struct {
				Seq    int64  `json:"source_seq"`
				Reason string `json:"reason"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Seq <= 0 || input.Reason != "repair_confirmed" {
				http.Error(w, "invalid request", http.StatusBadRequest)
				return
			}
			if worker.Retry(r.Context(), input.Seq, input.Reason) != nil {
				http.Error(w, "retry unavailable", http.StatusConflict)
				return
			}
			writeJSON(w, 200, map[string]bool{"retried": true})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
	s.mux.HandleFunc("GET /api/shadow/", handler)
	s.mux.HandleFunc("POST /api/shadow/", handler)
}
