// 运行与对话追溯页面：概览、场景、消息流、动作账本、回复依据、回复审批、成长审批。
(function (global) {
  "use strict";
  const UI = global.FishUI;
  const Pages = (global.FishPages = global.FishPages || {});

  const statusLabels = {
    available: "可用",
    unavailable: "异常/不可用",
    disabled: "未开启",
    stopped: "已停止",
    pending: "等待首轮观察",
    starting: "启动中",
    running: "运行中",
    idle: "视觉和 ASR 均关闭",
    degraded: "降级运行",
    normal: "正常",
    busy: "繁忙",
    text_only: "仅文本",
    read_only: "只读",
    offline: "离线",
  };

  // ==================== 1. 概览与直播运行 ====================
  Pages.overview = function mountOverview(root) {
    let usageDrawerOpen = false;
    let usageHours = "24";
    let loadVersion = 0;
    const renderWatchModalities = UI.bindWatchModalities(root, load);

    async function load(opts) {
      const version = ++loadVersion;
      if (!opts || !opts.silent) {
        const banner = root.querySelector("#ov-error-slot");
        if (banner) banner.innerHTML = "";
      }
      try {
        const data = await UI.api("/api/overview");
        if (version !== loadVersion) return;
        UI.updateGlobalChrome(data);
        renderOverview(data);
      } catch (err) {
        if (version !== loadVersion) return;
        const slot = root.querySelector("#ov-error-slot") || root;
        UI.renderErrorCard(slot, err, () => load());
      }
    }

    function setEl(id, text) {
      const el = document.getElementById(id);
      if (el) el.textContent = text;
    }

    function renderOverview(data) {
      const watch = data.watch || {};
      const metrics = data.metrics || {};
      const retry = data.retry_dead || {};
      const usage = data.usage || {};
      const recorded = (usage.recorded || {}).total || {};
      const byCategory = (usage.recorded || {}).by_category || {};
      const estimate = usage.estimate || {};
      const provider = usage.provider_billing || {};
      const receipts = data.recent_receipts_summary || {};
      const byCh = data.recent_confirmed_by_channel || {};
      const room = watch.room_id || watch.last_stream_id || "未配置直播间";
      const pendingCurrent = data.pending_current != null ? data.pending_current : (data.pending_approvals || 0);
      const pendingHist = data.pending_historical || 0;
      const hasAlert = (retry.action_unknown || 0) > 0 || (retry.action_dead || 0) > 0 || (watch.consecutive_failures || 0) > 0;

      const hero = document.getElementById("ov-hero");
      if (hero) {
        hero.className = "hero-banner" + (data.paused ? " is-paused" : hasAlert ? " is-danger" : "");
      }
      const deliveryLabel = data.dry_run === true ? "影子模拟（Dry-Run）" : data.dry_run === false ? "正式投递" : "未知";
      const replyLabel = data.paused ? "回复已暂停" : "自动回复运行中";
      setEl("ov-room", room);
      const badges = document.getElementById("ov-hero-badges");
      if (badges) {
        badges.innerHTML =
          UI.badge(deliveryLabel, data.dry_run ? "warn" : "ok") + " " +
          UI.badge(replyLabel, data.paused ? "warn" : "ok") + " " +
          UI.badge("模式：" + (statusLabels[data.mode] || data.mode || "未知"), "info") +
          (data.active_injections > 0 ? " " + UI.badge("生效临时注入 " + data.active_injections + " 条", "info") : "");
      }
      const toggleBtn = document.getElementById("ov-pause-toggle");
      if (toggleBtn) {
        toggleBtn.textContent = data.paused ? "恢复回复" : "暂停回复";
        toggleBtn.className = data.paused ? "btn btn-primary" : "btn btn-warn";
        toggleBtn.dataset.paused = data.paused ? "1" : "0";
      }

      // 看播启停按钮状态同步
      const watchRunning = !!watch.running;
      const watchCtrlOK = data.watch_control_available !== false;
      const canStartWatch = watch.can_start === true || watchRunning;
      ["ov-watch-toggle", "ov-watch-card-toggle"].forEach((btnId) => {
        const wBtn = document.getElementById(btnId);
        if (!wBtn) return;
        wBtn.dataset.running = watchRunning ? "1" : "0";
        if (!watchCtrlOK) {
          wBtn.textContent = "看播开关不可用";
          wBtn.disabled = true;
          wBtn.title = "当前运行模式未装配看播启停控制器";
        } else if (watchRunning) {
          wBtn.textContent = "停止看直播";
          wBtn.className = btnId === "ov-watch-card-toggle" ? "btn btn-sm btn-warn" : "btn btn-warn";
          wBtn.disabled = false;
          wBtn.title = "停止后台看播循环（不关闭主进程）";
        } else if (!canStartWatch) {
          wBtn.textContent = "未配置看播";
          wBtn.className = btnId === "ov-watch-card-toggle" ? "btn btn-sm" : "btn";
          wBtn.disabled = true;
          wBtn.title = watch.last_error || watch.modalities || "请在配置中启用 watch 并配置直播间与凭据";
        } else {
          wBtn.textContent = "启动看直播";
          wBtn.className = btnId === "ov-watch-card-toggle" ? "btn btn-sm btn-primary" : "btn btn-soft";
          wBtn.disabled = false;
          wBtn.title = "启动后台看播循环";
        }
      });

      const shutBtn = document.getElementById("ov-shutdown-btn");
      if (shutBtn) {
        shutBtn.disabled = data.shutdown_available === false;
        shutBtn.title = data.shutdown_available === false ? "当前模式未装配一键关闭" : "优雅关闭 fishd 进程";
      }

      // 看播与感知状态
      setEl("ov-watch-state", statusLabels[watch.state] || watch.state || "未装配");
      renderWatchModalities(data);
      setEl("ov-watch-success", UI.fmtTime(watch.last_success_at));
      setEl("ov-watch-failure", UI.fmtTime(watch.last_failure_at));
      setEl("ov-watch-next", UI.fmtTime(watch.next_run_at));
      setEl("ov-watch-fails", String(watch.consecutive_failures || 0));
      const errBox = document.getElementById("ov-watch-error-box");
      if (errBox) {
        if (watch.last_error) {
          errBox.hidden = false;
          errBox.textContent = "最近看播异常：" + watch.last_error;
        } else {
          errBox.hidden = true;
        }
      }

      // 投递与审批健康
      setEl("ov-pending-cur", UI.fmtNum(pendingCurrent));
      setEl("ov-pending-hist", UI.fmtNum(pendingHist));
      setEl("ov-acked-real", UI.fmtNum(receipts.real || 0));
      setEl("ov-acked-dry", UI.fmtNum(receipts.dry_run || 0));
      setEl("ov-ch-live", UI.fmtNum(byCh.live || 0));
      setEl("ov-ch-dm", UI.fmtNum(byCh.dm || 0));
      setEl("ov-ch-comment", UI.fmtNum(byCh.comment || 0));
      setEl("ov-queue", UI.fmtNum(metrics.queue_depth || 0));
      setEl("ov-retry-cnt", UI.fmtNum((retry.action_retry || 0) + (retry.opportunity_retry || 0)));
      setEl("ov-unknown-cnt", UI.fmtNum(retry.action_unknown || 0));
      setEl("ov-dead-cnt", UI.fmtNum((retry.action_dead || 0) + (retry.opportunity_dead || 0)));
      setEl("ov-expired-cnt", UI.fmtNum(retry.opportunity_expired || 0));
      const nonDeliveryReasons = retry.non_delivery_reasons || metrics.non_delivery_reasons || {};
      const reasonEntries = Object.keys(nonDeliveryReasons)
        .sort()
        .map((k) => k + ":" + UI.fmtNum(nonDeliveryReasons[k]));
      setEl("ov-non-delivery-reasons", reasonEntries.length > 0 ? reasonEntries.join(" · ") : "暂无");

      // 用量三区分（严格保留测试断言 ID 与语义）
      const calls = recorded.calls || 0;
      const unknownCalls = recorded.unknown_usage_calls || 0;
      setEl("overview-input", UI.formatTokenMetric(calls, recorded.prompt_known_calls || 0, recorded.prompt_tokens));
      setEl("overview-cached", UI.formatTokenMetric(calls, recorded.cached_known_calls || 0, recorded.cached_prompt_tokens));
      setEl("overview-output", UI.formatTokenMetric(calls, recorded.completion_known_calls || 0, recorded.completion_tokens));
      setEl("overview-calls", calls ? UI.fmtNum(calls) + " 次（缺失用量 " + UI.fmtNum(unknownCalls) + " 次）" : "0 次");
      const cats = [
        ["reply", "回复"],
        ["tool_loop", "工具循环"],
        ["vision", "视觉"],
        ["background", "后台任务"],
      ].map(([k, lbl]) => lbl + " " + UI.fmtNum((byCategory[k] && byCategory[k].calls) || 0) + "次");
      setEl("overview-categories", "分类统计：" + cats.join(" · "));
      setEl("overview-estimate", UI.formatEstimate(estimate));
      setEl("overview-estimate-note", estimate.note || "按本地报价与已记录用量估算，不代表实际扣费。");
      setEl("overview-provider-billing", provider.connected ? (provider.label || "已接入") : "未接入");
      setEl("overview-provider-note", provider.note || "尚无供应商实际账单数据源，实际扣费以供应商控制台账单为准。");

      // 最近观察跳转列表
      const obsList = document.getElementById("ov-recent-obs");
      if (obsList) {
        const obs = watch.recent_observations || [];
        if (obs.length === 0) {
          obsList.innerHTML = '<div class="muted">暂无最近看播观察记录。</div>';
        } else {
          obsList.innerHTML = obs
            .map(
              (o) =>
                '<div class="row-between" style="padding:6px 0;border-bottom:1px solid var(--border)">' +
                '<div>' + UI.badge(o.modality || "obs", "info") + ' <span class="mono">' + UI.esc(o.id) + "</span></div>" +
                '<div class="row">' +
                '<span class="muted">' + UI.fmtTime(o.end) + "</span>" +
                (o.thread_id ? '<a class="btn btn-sm" href="/messages?thread_id=' + encodeURIComponent(o.thread_id) + '">看消息</a>' : "") +
                "</div></div>"
            )
            .join("");
        }
      }

      const diag = document.getElementById("ov-diag-slot");
      if (diag) diag.innerHTML = UI.renderDiagnostics(data, "展开概览原始 JSON 诊断数据");
    }

    async function loadUsageDetail() {
      const box = document.getElementById("ov-usage-detail-body");
      if (!box) return;
      UI.renderLoading(box, "正在加载持久化用量明细…");
      try {
        const q = usageHours ? "?hours=" + encodeURIComponent(usageHours) + "&limit=30" : "?limit=30";
        const data = await UI.api("/api/usage" + q);
        const rows = data.recent || [];
        if (rows.length === 0) {
          box.innerHTML = UI.renderEmpty("该时间窗口暂无调用明细", "可切换时间范围或等待下一次模型调用。");
          return;
        }
        box.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>时间</th><th>用途</th><th>模型</th><th>输入 / 缓存 / 输出</th><th>状态</th>" +
          "</tr></thead><tbody>" +
          rows
            .map(
              (r) =>
                "<tr>" +
                '<td class="mono">' + UI.fmtTime(r.created_at) + "</td>" +
                "<td>" + UI.badge(r.purpose || "other", "neutral") + "</td>" +
                '<td class="mono">' + UI.esc(r.model || "未知") + "</td>" +
                '<td class="mono">' +
                (r.prompt_tokens == null ? "未知" : UI.fmtNum(r.prompt_tokens)) + " / " +
                (r.cached_prompt_tokens == null ? "未知" : UI.fmtNum(r.cached_prompt_tokens)) + " / " +
                (r.completion_tokens == null ? "未知" : UI.fmtNum(r.completion_tokens)) +
                "</td>" +
                "<td>" + (r.ok ? UI.badge("成功", "ok") : UI.badge(r.error_code || "失败", "danger")) + "</td>" +
                "</tr>"
            )
            .join("") +
          "</tbody></table></div>";
      } catch (err) {
        UI.renderErrorCard(box, err, loadUsageDetail);
      }
    }

    const toggleBtn = document.getElementById("ov-pause-toggle");
    if (toggleBtn) {
      toggleBtn.addEventListener("click", async () => {
        const paused = toggleBtn.dataset.paused === "1";
        toggleBtn.disabled = true;
        try {
          await UI.api(paused ? "/api/operator/resume" : "/api/operator/pause", {
            method: "POST",
            body: { reason: "overview_toggle" },
          });
          UI.toast(paused ? "已恢复自动回复" : "已暂停自动回复", "ok");
          await load();
        } catch (err) {
          UI.toast("操作失败：" + err.message, "danger");
        } finally {
          toggleBtn.disabled = false;
        }
      });
    }

    async function toggleWatch(btn) {
      const running = btn.dataset.running === "1";
      btn.disabled = true;
      try {
        await UI.api(running ? "/api/operator/watch/stop" : "/api/operator/watch/start", {
          method: "POST",
          body: { reason: "overview_watch_toggle" },
        });
        UI.toast(running ? "已停止后台看直播" : "已启动后台看直播", "ok");
        await load();
      } catch (err) {
        UI.toast("看播切换失败：" + err.message, "danger");
        btn.disabled = false;
      }
    }
    ["ov-watch-toggle", "ov-watch-card-toggle"].forEach((btnId) => {
      const wBtn = document.getElementById(btnId);
      if (wBtn) wBtn.addEventListener("click", () => toggleWatch(wBtn));
    });

    const shutBtn = document.getElementById("ov-shutdown-btn");
    if (shutBtn) {
      shutBtn.addEventListener("click", () => {
        UI.openShutdownModal((res) => {
          const slot = root.querySelector("#ov-error-slot");
          if (slot) {
            slot.innerHTML =
              '<div class="alert alert-warn"><strong>fishd 正在优雅关闭</strong><div>' +
              UI.esc((res && res.message) || "服务即将退出，如需重新使用请再次启动程序。") +
              "</div></div>";
          }
          shutBtn.disabled = true;
        });
      });
    }

    const usageBtn = document.getElementById("ov-toggle-usage-detail");
    const usagePanel = document.getElementById("ov-usage-detail-card");
    const usageHoursSel = document.getElementById("ov-usage-hours");
    if (usageBtn && usagePanel) {
      usageBtn.addEventListener("click", () => {
        usageDrawerOpen = !usageDrawerOpen;
        usagePanel.hidden = !usageDrawerOpen;
        usageBtn.textContent = usageDrawerOpen ? "收起用量明细" : "查看调用明细";
        if (usageDrawerOpen) loadUsageDetail();
      });
    }
    if (usageHoursSel) {
      usageHoursSel.addEventListener("change", () => {
        usageHours = usageHoursSel.value;
        loadUsageDetail();
      });
    }

    UI.setupShell(load);
    load();
  };

  // ==================== 2. 场景与会话 ====================
  Pages.scenes = function mountScenes(root) {
    root.innerHTML =
      '<div class="filter-bar">' +
      '<div class="field grow"><label for="sc-q">搜索场景 / 房间 / 摘要</label><input id="sc-q" class="input" placeholder="输入 thread_id、房间号或摘要关键词"></div>' +
      '<div class="field"><label for="sc-ch">通道</label><select id="sc-ch" class="select"><option value="">全部通道</option><option value="live">B站直播</option><option value="comment">B站评论</option><option value="dm">B站私信</option><option value="qq">QQ</option></select></div>' +
      '<button class="btn btn-primary" type="button" id="sc-search-btn">筛选</button>' +
      "</div>" +
      '<div id="sc-body"></div>';

    async function load() {
      const body = root.querySelector("#sc-body");
      UI.renderLoading(body, "正在加载活跃场景…");
      const params = new URLSearchParams();
      const q = root.querySelector("#sc-q").value.trim();
      const ch = root.querySelector("#sc-ch").value;
      if (q) params.set("q", q);
      if (ch) params.set("channel", ch);
      try {
        const data = await UI.api("/api/scenes?" + params.toString());
        const list = data.scenes || [];
        if (list.length === 0) {
          body.innerHTML = UI.renderEmpty("当前没有匹配的场景", "当直播弹幕、评论或私信入站后，会自动在此建立场景线程。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="grid-2">' +
          list
            .map((item) => {
              const t = item.thread || {};
              const tid = t.id || "";
              return (
                '<div class="card">' +
                '<div class="card-header"><div>' +
                '<h3 class="card-title mono">' + UI.esc(tid) + "</h3>" +
                '<div class="row" style="margin-top:6px">' +
                UI.badge(UI.channelLabel(t.channel), "info") +
                (t.private ? UI.badge("私密会话", "warn") : UI.badge("公开/房间", "ok")) +
                (item.active_injections > 0 ? UI.badge("临时注入 " + item.active_injections + " 条", "info") : "") +
                "</div></div>" +
                '<span class="muted">v' + UI.esc(item.version) + "</span></div>" +
                '<div class="quote-box">' + UI.esc(item.digest || "暂无场景摘要") + "</div>" +
                '<div class="row-between" style="margin-top:10px">' +
                '<div class="muted">参与者 ' + UI.fmtNum(item.participants) + " · 未答问题 " + UI.fmtNum(item.open_questions) + " · 更新 " + UI.fmtTime(t.updated_at) + "</div>" +
                '<div class="cell-actions">' +
                '<a class="btn btn-sm btn-primary" href="/messages?thread_id=' + encodeURIComponent(tid) + '">看消息</a>' +
                '<a class="btn btn-sm" href="/actions?thread_id=' + encodeURIComponent(tid) + '">看动作</a>' +
                '<a class="btn btn-sm" href="/memory?thread_id=' + encodeURIComponent(tid) + '">看记忆</a>' +
                '<a class="btn btn-sm btn-soft" href="/operator?thread_id=' + encodeURIComponent(tid) + '">临时注入</a>' +
                "</div></div></div>"
              );
            })
            .join("") +
          "</div>" +
          UI.renderDiagnostics(data);
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    root.querySelector("#sc-search-btn").addEventListener("click", load);
    root.querySelector("#sc-q").addEventListener("keydown", (e) => { if (e.key === "Enter") load(); });
    UI.setupShell(load);
    load();
  };

  // ==================== 3. 消息流 ====================
  Pages.messages = function mountMessages(root) {
    const qsp = UI.qs();
    root.innerHTML =
      '<div class="card" id="cont-card" style="margin-bottom:14px">' +
      '<div class="row-between"><div><h3 class="card-title">私信与评论离线接续账本</h3><p class="card-desc">独立区分采集水位、平台已读状态与回复处理账本。展示待回复、人工已处理与待核对记录，原因与水位可追溯；手动关闭期间的积压可在此明确选择处理。评论需要从对应楼层核对同账号的回复，查不全时进入待核对。私信遇到平台无法补齐的历史缺口时，下方会显示原因。</p></div>' +
      '<div class="row"><span class="badge badge-info">待回复 <strong id="cont-cnt-pending">0</strong></span>' +
      '<span class="badge badge-ok">人工已处理 <strong id="cont-cnt-manual">0</strong></span>' +
      '<span class="badge badge-warn">待核对 <strong id="cont-cnt-review">0</strong></span>' +
      '<select id="cont-status" class="select" style="width:auto"><option value="">全部账本状态</option><option value="pending_reply">待回复</option><option value="manual_replied">人工已处理</option><option value="needs_review">待核对</option><option value="replied_auto">自动已回复</option><option value="ignored">已忽略</option></select>' +
      '<button class="btn btn-sm" type="button" id="cont-refresh">刷新账本</button></div></div>' +
      '<div id="cont-gaps" style="margin-top:8px"></div>' +
      '<div id="cont-body" style="margin-top:10px"></div>' +
      "</div>" +
      '<div class="filter-bar">' +
      '<div class="field"><label for="msg-thread">场景 Thread ID</label><input id="msg-thread" class="input mono" value="' + UI.esc(qsp.get("thread_id") || "") + '" placeholder="如 live:100001"></div>' +
      '<div class="field"><label for="msg-ch">通道</label><select id="msg-ch" class="select"><option value="">全部通道</option><option value="live">B站直播</option><option value="comment">B站评论</option><option value="dm">B站私信</option><option value="qq">QQ</option></select></div>' +
      '<div class="field"><label for="msg-scope">可见范围</label><select id="msg-scope" class="select"><option value="">全部范围</option><option value="public">公开 public</option><option value="room">房间 room</option><option value="user_private">私密 user_private</option></select></div>' +
      '<div class="field"><label for="msg-actor">观众 UID</label><input id="msg-actor" class="input mono" value="' + UI.esc(qsp.get("actor_id") || "") + '" placeholder="精确 UID"></div>' +
      '<div class="field grow"><label for="msg-q">关键词</label><input id="msg-q" class="input" value="' + UI.esc(qsp.get("q") || "") + '" placeholder="搜索消息正文、昵称或事件 ID"></div>' +
      '<button class="btn btn-primary" type="button" id="msg-btn">筛选</button>' +
      "</div>" +
      '<div id="msg-body"></div>';

    async function loadContinuity() {
      const box = root.querySelector("#cont-body");
      if (!box) return;
      const params = new URLSearchParams({ limit: "30" });
      const st = root.querySelector("#cont-status").value;
      const ch = root.querySelector("#msg-ch").value;
      if (st) params.set("status", st);
      if (ch === "dm" || ch === "comment") params.set("channel", ch);
      try {
        const data = await UI.api("/api/continuity?" + params.toString());
        const sum = data.summary || {};
        root.querySelector("#cont-cnt-pending").textContent = String(sum.pending_reply || 0);
        root.querySelector("#cont-cnt-manual").textContent = String(sum.manual_replied || 0);
        root.querySelector("#cont-cnt-review").textContent = String(sum.needs_review || 0);
        const gapBox = root.querySelector("#cont-gaps");
        if (gapBox) {
          const gapCursors = (data.cursors || []).filter((c) => c.pending_from_seq && c.pending_from_seq !== "0");
          if (gapCursors.length > 0) {
            gapBox.innerHTML =
              '<div class="alert alert-warn"><strong>检测到未补齐采集水位缺口（' + gapCursors.length + " 项）</strong>" +
              gapCursors
                .map(
                  (c) =>
                    '<div class="mono" style="margin-top:4px">' +
                    UI.esc(c.channel) + " · 账号 " + UI.esc(c.account_id) + " · 目标 " + UI.esc(c.target_key) +
                    " · 连续水位=" + UI.esc(c.cursor_seq || "—") +
                    " · 缺口上沿=" + UI.esc(c.pending_from_seq) +
                    (c.gap_reason ? " · 原因：" + UI.esc(c.gap_reason) : "") +
                    "</div>"
                )
                .join("") +
              "</div>";
          } else {
            gapBox.innerHTML = "";
          }
        }
        const items = data.items || [];
        if (items.length === 0) {
          box.innerHTML = '<div class="muted">当前筛选条件下暂无离线接续处理账本记录。</div>';
          return;
        }
        box.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>通道 / 消息</th><th>平台已读</th><th>处理状态</th><th>原因与水位追溯</th><th>操作</th>" +
          "</tr></thead><tbody>" +
          items
            .map((it) => {
              const badgeTone =
                it.status === "pending_reply"
                  ? "info"
                  : it.status === "manual_replied" || it.status === "replied_auto"
                  ? "ok"
                  : it.status === "needs_review"
                  ? "warn"
                  : "neutral";
              const actionsHTML =
                it.status === "needs_review"
                  ? '<div class="cell-actions">' +
                    '<button class="btn btn-sm btn-primary" type="button" data-cont-act="reply" data-cont-id="' + UI.esc(it.event_id) + '">选择回复</button>' +
                    '<button class="btn btn-sm" type="button" data-cont-act="manual_replied" data-cont-id="' + UI.esc(it.event_id) + '">标为人工已处理</button>' +
                    '<button class="btn btn-sm" type="button" data-cont-act="ignore" data-cont-id="' + UI.esc(it.event_id) + '">忽略</button>' +
                    "</div>"
                  : '<span class="muted">—</span>';
              const extraTrace =
                (it.cursor_snapshot ? '<div class="mono muted">水位：' + UI.esc(it.cursor_snapshot) + "</div>" : "") +
                (it.remote_outbound_id ? '<div class="mono muted">远端出站：' + UI.esc(it.remote_outbound_id) + (it.remote_outbound_seq ? " #" + UI.esc(it.remote_outbound_seq) : "") + "</div>" : "") +
                (it.action_id ? '<div class="mono muted">动作：' + UI.esc(it.action_id) + "</div>" : "");
              return (
                "<tr>" +
                '<td><div>' + UI.badge(UI.channelLabel(it.channel), "info") + ' <span class="mono muted">' + UI.esc(it.event_id) + "</span></div>" +
                '<div style="margin-top:4px">' + UI.esc(it.text || "（无正文）") + "</div></td>" +
                "<td>" + UI.badge(it.read_status_label || it.read_status || "未知", "neutral") + "</td>" +
                "<td>" + UI.badge(it.status_label || it.status, badgeTone) + "</td>" +
                '<td><div class="mono">' + UI.esc(it.reason_code || "—") + '</div><div class="muted">' + UI.esc(it.reason_detail || "") + "</div>" + extraTrace + "</td>" +
                "<td>" + actionsHTML + "</td>" +
                "</tr>"
              );
            })
            .join("") +
          "</tbody></table></div>";

        box.querySelectorAll("[data-cont-act]").forEach((btn) => {
          btn.addEventListener("click", async () => {
            const eventID = btn.dataset.contId;
            const decision = btn.dataset.contAct;
            btn.disabled = true;
            try {
              await UI.api("/api/continuity/" + encodeURIComponent(eventID) + "/resolve", {
                method: "POST",
                body: { decision: decision, reason: "面板明确选择处理" },
              });
              UI.toast("已更新处理状态", "ok");
              await loadContinuity();
              await load();
            } catch (err) {
              UI.toast("处理失败：" + err.message, "danger");
              btn.disabled = false;
            }
          });
        });
      } catch (err) {
        box.innerHTML = '<div class="muted">离线接续账本加载失败：' + UI.esc(err.message) + "</div>";
      }
    }

    async function load() {
      const body = root.querySelector("#msg-body");
      UI.renderLoading(body, "正在加载消息流与关联动作…");
      const params = new URLSearchParams({ limit: "80" });
      const tid = root.querySelector("#msg-thread").value.trim();
      const ch = root.querySelector("#msg-ch").value;
      const scope = root.querySelector("#msg-scope").value;
      const actor = root.querySelector("#msg-actor").value.trim();
      const q = root.querySelector("#msg-q").value.trim();
      if (tid) params.set("thread_id", tid);
      if (ch) params.set("channel", ch);
      if (scope) params.set("scope", scope);
      if (actor) params.set("actor_id", actor);
      if (q) params.set("q", q);
      try {
        const data = await UI.api("/api/messages?" + params.toString());
        const list = data.messages || [];
        if (list.length === 0) {
          body.innerHTML = UI.renderEmpty("没有符合条件的消息", "尝试放宽筛选条件，或从「场景与会话」选择有记录的线程。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>时间 / 序号</th><th>场景与范围</th><th>发送者</th><th>消息内容</th><th>关联动作与回复依据</th>" +
          "</tr></thead><tbody>" +
          list
            .map((m, idx) => {
              const links = m.related_actions || [];
              let relHTML = '<span class="muted">无关联动作</span>';
              if (links.length > 0) {
                relHTML = links
                  .map(
                    (a) =>
                      '<div style="margin-bottom:6px">' +
                      UI.actionStatusBadge(a) +
                      ' <div class="muted" style="margin:3px 0">' + UI.esc(a.text || "") + "</div>" +
                      '<div class="cell-actions">' +
                      '<a class="btn btn-sm" href="/actions?event_id=' + encodeURIComponent(m.id) + '">看动作</a>' +
                      (a.context_snapshot_id
                        ? '<a class="btn btn-sm btn-soft" href="/why?snapshot_id=' + encodeURIComponent(a.context_snapshot_id) + "&action_id=" + encodeURIComponent(a.action_id) + '">为什么这样回复</a>'
                        : '<span class="muted">无快照 ID</span>') +
                      "</div></div>"
                  )
                  .join("");
              }
              return (
                "<tr>" +
                '<td class="mono">' + UI.fmtTime(m.at) + '<div class="muted">#' + UI.esc(m.seq) + "</div></td>" +
                '<td><div class="mono">' + UI.esc(m.thread_id) + '</div><div class="row" style="margin-top:4px">' +
                UI.badge(UI.channelLabel(m.channel), "info") + " " + UI.scopeBadge(m.scope) + "</div></td>" +
                '<td><strong>' + UI.esc(m.actor_name || m.actor_id || "未知") + '</strong><div class="mono muted">' + UI.esc(m.actor_id || "—") + "</div></td>" +
                '<td class="cell-text">' + UI.esc(m.text || "（空正文）") +
                '<div style="margin-top:4px"><button class="btn btn-sm" type="button" data-msg-idx="' + idx + '">详情</button></div></td>' +
                "<td>" + relHTML + "</td>" +
                "</tr>"
              );
            })
            .join("") +
          "</tbody></table></div>" +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-msg-idx]").forEach((btn) => {
          btn.addEventListener("click", () => {
            const m = list[Number(btn.dataset.msgIdx)];
            UI.openModal(
              "消息详情 · " + (m.id || ""),
              '<div class="kv-grid">' +
                '<div class="kv-item"><div class="kv-key">事件 ID</div><div class="kv-val mono">' + UI.esc(m.id) + "</div></div>" +
                '<div class="kv-item"><div class="kv-key">场景 Thread</div><div class="kv-val mono">' + UI.esc(m.thread_id) + "</div></div>" +
                '<div class="kv-item"><div class="kv-key">通道 / 类型</div><div class="kv-val">' + UI.esc(UI.channelLabel(m.channel) + " / " + m.kind) + "</div></div>" +
                '<div class="kv-item"><div class="kv-key">发送者 / UID</div><div class="kv-val">' + UI.esc((m.actor_name || "—") + " (" + (m.actor_id || "—") + ")") + "</div></div>" +
                '<div class="kv-item"><div class="kv-key">可见范围</div><div class="kv-val">' + UI.esc(m.scope) + "</div></div>" +
                '<div class="kv-item"><div class="kv-key">发生时间</div><div class="kv-val mono">' + UI.fmtTime(m.at) + "</div></div>" +
                "</div>" +
                '<div class="quote-box" style="margin-top:14px">' + UI.esc(m.text || "（无正文）") + "</div>" +
                UI.renderDiagnostics(m, "查看该条消息原始 JSON"),
              '<a class="btn btn-soft" href="/memory?owner_id=' + encodeURIComponent(m.actor_id || "") + '">查看该观众记忆</a>' +
                '<button class="btn" type="button" data-close-modal>关闭</button>'
            );
          });
        });
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    root.querySelector("#msg-btn").addEventListener("click", () => { loadContinuity(); load(); });
    root.querySelector("#cont-refresh").addEventListener("click", loadContinuity);
    root.querySelector("#cont-status").addEventListener("change", loadContinuity);
    root.querySelector("#msg-q").addEventListener("keydown", (e) => { if (e.key === "Enter") load(); });
    UI.setupShell(() => { loadContinuity(); load(); });
    loadContinuity();
    load();
  };

  // ==================== 4. 动作账本 ====================
  Pages.actions = function mountActions(root) {
    const qsp = UI.qs();
    root.innerHTML =
      '<div class="card"><div class="row-between"><div><h2 class="card-title">最近 50 条动作与投递回执</h2><p class="card-desc">区分真实平台回执、模拟回执（Dry-Run）、当前待审、历史待审与结果待确认。</p></div></div></div>' +
      '<div class="filter-bar">' +
      '<div class="field"><label for="act-status">动作状态</label><select id="act-status" class="select">' +
      '<option value="">全部状态</option><option value="acked">已确认 acked</option><option value="waiting_approval">等待审批</option><option value="retry_wait">退避重试中</option><option value="unknown">结果待确认</option><option value="dead">发送失败 dead</option><option value="rejected">已拒绝</option>' +
      "</select></div>" +
      '<div class="field"><label for="act-receipt">回执性质</label><select id="act-receipt" class="select"><option value="">全部</option><option value="real">真实平台回执</option><option value="dry_run">模拟回执 Dry-Run</option><option value="none">无回执/未确认</option></select></div>' +
      '<div class="field"><label for="act-ch">通道</label><select id="act-ch" class="select"><option value="">全部通道</option><option value="live">B站直播</option><option value="comment">B站评论</option><option value="dm">B站私信</option><option value="qq">QQ</option></select></div>' +
      '<div class="field"><label for="act-thread">场景 Thread ID</label><input id="act-thread" class="input mono" value="' + UI.esc(qsp.get("thread_id") || "") + '"></div>' +
      '<div class="field"><label for="act-event">触发事件 ID</label><input id="act-event" class="input mono" value="' + UI.esc(qsp.get("event_id") || "") + '"></div>' +
      '<div class="field grow"><label for="act-q">关键词</label><input id="act-q" class="input" placeholder="正文、动作 ID 或失败码"></div>' +
      '<button class="btn btn-primary" type="button" id="act-btn">筛选</button>' +
      "</div>" +
      '<div id="act-body"></div>';

    if (qsp.get("status")) root.querySelector("#act-status").value = qsp.get("status");

    async function load() {
      const body = root.querySelector("#act-body");
      UI.renderLoading(body, "正在加载动作账本…");
      const params = new URLSearchParams({ limit: "50" });
      [["status", "#act-status"], ["receipt_kind", "#act-receipt"], ["channel", "#act-ch"], ["thread_id", "#act-thread"], ["event_id", "#act-event"], ["q", "#act-q"]].forEach(([k, sel]) => {
        const v = root.querySelector(sel).value.trim();
        if (v) params.set(k, v);
      });
      try {
        const data = await UI.api("/api/actions?" + params.toString());
        const list = data.actions || [];
        if (list.length === 0) {
          body.innerHTML = UI.renderEmpty("没有匹配的动作记录", "当前筛选条件下暂无已生成或已投递的回复动作。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>时间 / 渠道</th><th>投递状态与回执</th><th>回复正文与触发消息</th><th>操作</th>" +
          "</tr></thead><tbody>" +
          list
            .map((a, idx) => {
              const trig = a.trigger_event
                ? '<div class="muted" style="margin-top:4px">回应 ' + UI.esc(a.trigger_event.actor_name || a.trigger_event.actor_id) + "：「" + UI.esc(a.trigger_event.text) + "」</div>"
                : a.reply_to_event_id
                ? '<div class="muted mono" style="margin-top:4px">回应事件 ' + UI.esc(a.reply_to_event_id) + "</div>"
                : '<div class="muted" style="margin-top:4px">未关联触发原消息</div>';
              const receiptNote = a.receipt
                ? '<div class="mono muted" style="margin-top:4px">回执 ' + UI.esc(a.receipt.platform_msg_id || "—") + " · " + UI.esc(a.receipt.evidence || "—") + "</div>"
                : a.failure_code
                ? '<div class="muted" style="color:var(--danger);margin-top:4px">失败码：' + UI.esc(a.failure_code) + "</div>"
                : a.historical_reason
                ? '<div class="muted" style="margin-top:4px">' + UI.esc(a.historical_reason) + "</div>"
                : "";
              return (
                "<tr>" +
                '<td><div class="mono">' + UI.fmtTime(a.created_at) + '</div><div class="row" style="margin-top:4px">' + UI.badge(UI.channelLabel(a.channel), "info") + ' <span class="mono muted">' + UI.esc(a.thread_id) + "</span></div></td>" +
                "<td>" + UI.actionStatusBadge(a) + '<div class="muted" style="margin-top:4px">' + UI.esc(a.delivery_stage || "") + " · 尝试 " + UI.esc(a.attempts || 0) + " 次</div>" + receiptNote + "</td>" +
                '<td class="cell-text"><strong>' + UI.esc(a.text) + "</strong>" + trig + "</td>" +
                '<td><div class="cell-actions">' +
                '<button class="btn btn-sm" type="button" data-act-idx="' + idx + '">详情</button>' +
                (a.context_snapshot_id
                  ? '<a class="btn btn-sm btn-soft" href="/why?snapshot_id=' + encodeURIComponent(a.context_snapshot_id) + "&action_id=" + encodeURIComponent(a.id) + '">为什么这样回复</a>'
                  : '<a class="btn btn-sm" href="/why?action_id=' + encodeURIComponent(a.id) + '">查依据</a>') +
                "</div></td></tr>"
              );
            })
            .join("") +
          "</tbody></table></div>" +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-act-idx]").forEach((btn) => {
          btn.addEventListener("click", () => openActionModal(list[Number(btn.dataset.actIdx)]));
        });
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    function openActionModal(a) {
      const attempts = a.attempts_list || [];
      const attemptsHTML = attempts.length
        ? attempts
            .map(
              (at) =>
                '<div class="kv-item"><div class="kv-key">第 ' + at.number + " 次尝试 · " + UI.esc(at.status) + '</div><div class="kv-val mono">' +
                UI.fmtTime(at.started_at) + (at.platform_msg_id ? " · msg=" + UI.esc(at.platform_msg_id) : "") + (at.error_code ? " · err=" + UI.esc(at.error_code) : "") +
                "</div></div>"
            )
            .join("")
        : '<div class="muted">无投递尝试记录。</div>';
      UI.openModal(
        "动作详情 · " + a.id,
        '<div class="row" style="margin-bottom:10px">' + UI.actionStatusBadge(a) + " " + UI.badge(UI.channelLabel(a.channel), "info") + "</div>" +
          '<div class="quote-box">' + UI.esc(a.text) + "</div>" +
          '<div class="kv-grid">' +
          '<div class="kv-item"><div class="kv-key">投递阶段</div><div class="kv-val">' + UI.esc(a.delivery_stage) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">回执性质</div><div class="kv-val">' + (a.receipt_kind === "real" ? "真实平台回执" : a.receipt_kind === "dry_run" ? "模拟回执 (Dry-Run)" : "无回执证据") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">平台回执 ID</div><div class="kv-val mono">' + UI.esc((a.receipt && a.receipt.platform_msg_id) || "无") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">回执证据</div><div class="kv-val">' + UI.esc((a.receipt && a.receipt.evidence) || "无") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">策略原因</div><div class="kv-val">' + UI.esc(a.policy_reason || a.policy_code || "无") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">确认时间</div><div class="kv-val mono">' + UI.fmtTime(a.acked_at) + "</div></div>" +
          "</div>" +
          '<h4 style="margin:14px 0 8px">投递尝试时间线</h4><div class="stack">' + attemptsHTML + "</div>" +
          UI.renderDiagnostics(a, "展开动作原始 JSON"),
        (a.context_snapshot_id
          ? '<a class="btn btn-primary" href="/why?snapshot_id=' + encodeURIComponent(a.context_snapshot_id) + "&action_id=" + encodeURIComponent(a.id) + '">打开回复依据 (/why)</a>'
          : "") + '<button class="btn" type="button" data-close-modal>关闭</button>'
      );
    }

    root.querySelector("#act-btn").addEventListener("click", load);
    UI.setupShell(load);
    load();
  };

  // ==================== 5. 回复依据 (/why) ====================
  Pages.why = function mountWhy(root) {
    const qsp = UI.qs();
    root.innerHTML =
      '<div class="card"><div class="card-header"><div><h2 class="card-title">为什么这样回复（ContextSnapshot 追溯）</h2><p class="card-desc">查看某次回复收到了什么、为何决定回复、本轮是否采用临时注入、上下文预算与平台回执。</p></div></div>' +
      '<div class="filter-bar" style="margin-bottom:0">' +
      '<div class="field grow"><label for="why-recent">快速选择最近快照</label><select id="why-recent" class="select"><option value="">正在加载最近快照…</option></select></div>' +
      '<div class="field"><label for="why-snap">Snapshot ID</label><input id="why-snap" class="input mono" value="' + UI.esc(qsp.get("snapshot_id") || "") + '" placeholder="ctx-..."></div>' +
      '<div class="field"><label for="why-act">Action ID（可选）</label><input id="why-act" class="input mono" value="' + UI.esc(qsp.get("action_id") || "") + '" placeholder="act-..."></div>' +
      '<button class="btn btn-primary" type="button" id="why-btn">查询依据</button>' +
      "</div></div>" +
      '<div id="why-body"></div>';

    async function loadRecent() {
      const sel = root.querySelector("#why-recent");
      try {
        const data = await UI.api("/api/snapshots?limit=25");
        const list = data.snapshots || [];
        if (list.length === 0) {
          sel.innerHTML = '<option value="">暂无已记录的上下文快照</option>';
          return;
        }
        sel.innerHTML =
          '<option value="">— 选择一次最近的回复快照 —</option>' +
          list
            .map(
              (s) =>
                '<option value="' + UI.esc(s.id) + '">' +
                UI.esc(UI.fmtTime(s.created_at) + " · " + s.thread_id + (s.injection_applied ? " [含临时注入]" : "") + (s.trigger_preview ? " · " + s.trigger_preview.slice(0, 26) : "")) +
                "</option>"
            )
            .join("");
        if (!root.querySelector("#why-snap").value && !root.querySelector("#why-act").value && list.length > 0) {
          root.querySelector("#why-snap").value = list[0].id;
          sel.value = list[0].id;
          await loadExplain();
        }
      } catch (_) {
        sel.innerHTML = '<option value="">无法读取快照列表，请直接输入 ID</option>';
      }
    }

    async function loadExplain() {
      const body = root.querySelector("#why-body");
      const snapID = root.querySelector("#why-snap").value.trim();
      const actID = root.querySelector("#why-act").value.trim();
      if (!snapID && !actID) {
        body.innerHTML = UI.renderEmpty("请选择一次回复或输入 Snapshot / Action ID", "也可以从「消息流」或「动作账本」直接点击「为什么这样回复」进入。");
        return;
      }
      UI.renderLoading(body, "正在读取上下文快照与回执证据…");
      const params = new URLSearchParams();
      if (snapID) params.set("snapshot_id", snapID);
      if (actID) params.set("action_id", actID);
      try {
        const data = await UI.api("/api/explain?" + params.toString());
        const snap = data.snapshot || {};
        const manifest = snap.Manifest || snap.manifest || {};
        const triggers = snap.Triggers || [];
        const op = data.opportunity;
        const act = data.action;
        const receipt = data.receipt;
        const applied = data.applied_injections || [];
        const budget = manifest.budget || snap.Budget || {};
        const sections = budget.sections || [];
        const items = manifest.items || [];

        const injHTML = data.injection_applied
          ? '<div class="alert alert-info"><div><strong>本轮已采用临时注入（共 ' + applied.length + " 条）</strong>" +
            '<div class="stack" style="margin-top:8px">' +
            applied
              .map(
                (inj) =>
                  '<div class="kv-item"><div class="kv-key">' + UI.badge(UI.injectionKindLabel(inj.kind), "info") + ' · 场景 <span class="mono">' + UI.esc(inj.thread_id) + '</span> · 有效期至 ' + UI.fmtTime(inj.expires_at) + "</div>" +
                  '<div class="kv-val" style="margin-top:4px">' + UI.esc(inj.content) + "</div></div>"
              )
              .join("") +
            "</div></div></div>"
          : '<div class="alert" style="background:var(--surface-subtle)"><div><strong>本轮未采用临时注入</strong><div class="muted">当前场景在本轮上下文编译时没有生效中的主人临时注入。</div></div></div>';

        const trigHTML = triggers.length
          ? triggers
              .map(
                (t) =>
                  '<div class="quote-box"><strong>' + UI.esc(t.actor_name || t.actor_id || "观众") + '</strong> <span class="muted mono">' + UI.fmtTime(t.occurred_at) + " · " + UI.esc(t.event_id) + "</span><div>" + UI.esc(t.text) + "</div></div>"
              )
              .join("")
          : '<div class="muted">快照未记录明确触发消息（可能为场景级或旧版快照）。</div>';

        const opHTML = op
          ? '<div class="kv-grid">' +
            '<div class="kv-item"><div class="kv-key">机会 ID</div><div class="kv-val mono">' + UI.esc(op.id) + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">回复对象</div><div class="kv-val">' + UI.esc(op.addressee_name || op.addressee_id || "房间公共") + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">显著度 / 模式</div><div class="kv-val">' + Number(op.salience || 0).toFixed(2) + " / " + UI.esc(op.mode) + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">决定原因</div><div class="kv-val">' + UI.esc(op.reason || "未记录") + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">合并原因</div><div class="kv-val">' + UI.esc(op.merge_reason || "无合并") + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">机会状态</div><div class="kv-val">' + UI.esc(op.status) + "</div></div>" +
            "</div>"
          : '<div class="muted">未关联到 reply_opportunity 记录（如实显示）。</div>';

        const actHTML = act
          ? '<div class="row" style="margin-bottom:8px">' + UI.actionStatusBadge(Object.assign({}, act, { receipt_kind: data.receipt_kind })) + ' <span class="muted">' + UI.esc(data.delivery_stage || "") + "</span></div>" +
            '<div class="quote-box">' + UI.esc(act.text) + "</div>" +
            '<div class="kv-grid">' +
            '<div class="kv-item"><div class="kv-key">动作 ID</div><div class="kv-val mono">' + UI.esc(act.id) + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">是否发出 / 尝试次数</div><div class="kv-val">' + (act.attempts > 0 ? "已尝试 " + act.attempts + " 次" : "尚未外发") + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">平台回执</div><div class="kv-val">' +
            (receipt && receipt.verified
              ? (data.receipt_kind === "dry_run" ? "模拟回执 (Dry-Run)" : "真实平台确认") + " · " + UI.esc(receipt.platform_msg_id)
              : "尚无已验证回执") +
            "</div></div>" +
            '<div class="kv-item"><div class="kv-key">策略与失败说明</div><div class="kv-val">' + UI.esc(act.policy_reason || act.failure_code || "正常放行") + "</div></div>" +
            "</div>"
          : '<div class="muted">该快照尚未关联到外发动作（可能仅完成编译或未生成外发提案）。</div>';

        const used = budget.used_tokens || 0;
        const maxT = budget.max_tokens || 1;
        const pct = Math.min(100, Math.round((used / maxT) * 100));

        body.innerHTML =
          injHTML +
          '<div class="grid-2">' +
          '<div class="card"><h3 class="card-title">1. 收到了什么（触发事件）</h3>' + trigHTML + "</div>" +
          '<div class="card"><h3 class="card-title">2. 为什么决定回复</h3>' + opHTML + "</div>" +
          "</div>" +
          '<div class="card"><h3 class="card-title">3. 最终动作与平台回执</h3>' + actHTML + "</div>" +
          '<div class="card"><h3 class="card-title">4. 上下文编译预算与来源证据</h3>' +
          '<div class="meter-row"><div class="meter-head"><span>Token 预算使用</span><span class="mono">' + UI.fmtNum(used) + " / " + UI.fmtNum(maxT) + " (" + pct + "%)</span></div>" +
          '<div class="meter-track"><div class="meter-fill' + (pct > 85 ? " warn" : "") + '" style="width:' + pct + '%"></div></div></div>' +
          '<div class="table-wrap" style="margin-top:10px"><table class="data-table"><thead><tr><th>上下文段</th><th>优先级</th><th>估算 Token</th><th>纳入状态</th></tr></thead><tbody>' +
          sections
            .map(
              (s) =>
                '<tr><td class="mono">' + UI.esc(s.section) + '</td><td class="num">' + UI.esc(s.priority) + '</td><td class="mono">' + UI.fmtNum(s.estimated_tokens) + "</td><td>" +
                (s.included ? (s.truncated ? UI.badge("已纳入（有裁剪）", "warn") : UI.badge("已纳入", "ok")) : UI.badge("超出预算已丢弃", "neutral")) +
                "</td></tr>"
            )
            .join("") +
          "</tbody></table></div>" +
          '<div style="margin-top:12px"><strong>引用来源（' + items.length + ' 项）</strong><div class="chip-list" style="margin-top:6px">' +
          (items.length
            ? items.map((it) => '<span class="chip mono">' + UI.esc(it.kind + ":" + it.id + (it.label ? " (" + it.label + ")" : "")) + "</span>").join("")
            : '<span class="muted">无显式来源引用</span>') +
          "</div></div></div>" +
          (snap.Rendered
            ? '<details class="diag-box"><summary>展开模型实际收到的渲染上下文（Rendered Prompt）</summary><pre>' + UI.esc(snap.Rendered) + "</pre></details>"
            : "") +
          UI.renderDiagnostics(data, "展开完整 Explain 原始 JSON 诊断数据");
      } catch (err) {
        UI.renderErrorCard(body, err, loadExplain);
      }
    }

    root.querySelector("#why-recent").addEventListener("change", (e) => {
      if (e.target.value) {
        root.querySelector("#why-snap").value = e.target.value;
        root.querySelector("#why-act").value = "";
        loadExplain();
      }
    });
    root.querySelector("#why-btn").addEventListener("click", loadExplain);
    UI.setupShell(() => { loadRecent(); if (root.querySelector("#why-snap").value || root.querySelector("#why-act").value) loadExplain(); });
    loadRecent();
    if (qsp.get("snapshot_id") || qsp.get("action_id")) loadExplain();
  };

  // ==================== 6. 回复审批 ====================
  Pages.approvals = function mountApprovals(root) {
    root.innerHTML = '<div id="ap-body"></div>';

    async function load() {
      const body = root.querySelector("#ap-body");
      UI.renderLoading(body, "正在加载待审批队列…");
      try {
        const data = await UI.api("/api/approvals");
        const current = data.current || [];
        const historical = data.historical || [];
        const history = data.history || [];

        const renderQueue = (list, isHistorical) => {
          if (list.length === 0) {
            return UI.renderEmpty(
              isHistorical ? "没有历史残留待审" : "当前没有待审批的回复",
              isHistorical ? "没有来自旧会话或过期的滞留审批。" : "自动放行或暂无触发高风险/需审核的回复。"
            );
          }
          return (
            '<div class="stack">' +
            list
              .map(
                (a) =>
                  '<div class="card" style="margin-bottom:0">' +
                  '<div class="row-between">' +
                  '<div class="row">' +
                  (isHistorical ? UI.badge("历史待审", "neutral") : UI.badge("当前待审批", "warn")) +
                  UI.badge(UI.channelLabel(a.channel), "info") +
                  (data.dry_run ? UI.badge("影子模式：批准后仅模拟投递", "warn") : UI.badge("正式投递：批准后将真实发出", "danger")) +
                  "</div>" +
                  '<span class="mono muted">' + UI.fmtTime(a.created_at) + "</span></div>" +
                  (a.historical_reason ? '<div class="alert alert-warn" style="margin:10px 0 6px">' + UI.esc(a.historical_reason) + "</div>" : "") +
                  (a.trigger_event
                    ? '<div class="muted" style="margin-top:8px">原消息（' + UI.esc(a.trigger_event.actor_name || a.trigger_event.actor_id) + "）：" + UI.esc(a.trigger_event.text) + "</div>"
                    : "") +
                  '<div class="quote-box"><strong>拟回复内容：</strong>' + UI.esc(a.text) + "</div>" +
                  '<div class="row-between" style="margin-top:10px">' +
                  '<div class="muted">场景 <span class="mono">' + UI.esc(a.thread_id) + "</span> · 原因：" + UI.esc(a.policy_reason || a.policy_code || "策略要求人工确认") + "</div>" +
                  '<div class="row">' +
                  '<input class="input" style="width:180px" placeholder="审批备注（可选）" data-ap-reason="' + UI.esc(a.id) + '">' +
                  '<button class="btn btn-primary btn-sm" type="button" data-ap-approve="' + UI.esc(a.id) + '">批准</button>' +
                  '<button class="btn btn-danger btn-sm" type="button" data-ap-reject="' + UI.esc(a.id) + '">拒绝</button>' +
                  (a.context_snapshot_id ? '<a class="btn btn-sm btn-soft" href="/why?snapshot_id=' + encodeURIComponent(a.context_snapshot_id) + "&action_id=" + encodeURIComponent(a.id) + '">看依据</a>' : "") +
                  "</div></div></div>"
              )
              .join("") +
            "</div>"
          );
        };

        body.innerHTML =
          '<div class="card"><div class="card-header"><div><h2 class="card-title">当前待审批（' + current.length + '）</h2><p class="card-desc">本轮会话内新生成、需要主人决定是否放行的回复。</p></div></div>' +
          renderQueue(current, false) + "</div>" +
          '<div class="card"><div class="card-header"><div><h2 class="card-title">历史待审（' + historical.length + '）</h2><p class="card-desc">早于本次启动、超过截止时间或已过时的旧待审，请谨慎核对避免误发。</p></div></div>' +
          renderQueue(historical, true) + "</div>" +
          '<div class="card"><div class="card-header"><div><h2 class="card-title">最近审批记录（' + history.length + "）</h2></div></div>" +
          (history.length === 0
            ? UI.renderEmpty("暂无历史审批记录", "")
            : '<div class="table-wrap"><table class="data-table"><thead><tr><th>时间</th><th>动作 ID</th><th>决定</th><th>操作者</th><th>备注</th></tr></thead><tbody>' +
              history
                .map(
                  (h) =>
                    '<tr><td class="mono">' + UI.fmtTime(h.decided_at || h.requested_at) + '</td><td class="mono">' + UI.esc(h.action_id) + "</td><td>" +
                    UI.badge(h.status === "approved" ? "已批准" : h.status === "rejected" ? "已拒绝" : h.status, h.status === "approved" ? "ok" : "neutral") +
                    "</td><td>" + UI.esc(h.decided_by || "—") + "</td><td>" + UI.esc(h.reason || "—") + "</td></tr>"
                )
                .join("") +
              "</tbody></table></div>") +
          "</div>" +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-ap-approve]").forEach((btn) => {
          btn.addEventListener("click", () => decide(btn.dataset.apApprove, true, btn));
        });
        body.querySelectorAll("[data-ap-reject]").forEach((btn) => {
          btn.addEventListener("click", () => decide(btn.dataset.apReject, false, btn));
        });
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    async function decide(id, approve, btn) {
      const input = root.querySelector('[data-ap-reason="' + CSS.escape(id) + '"]');
      const reason = input ? input.value.trim() : "";
      btn.disabled = true;
      try {
        await UI.api("/api/approvals/" + encodeURIComponent(id) + "/" + (approve ? "approve" : "reject"), {
          method: "POST",
          body: { reason: reason || (approve ? "面板批准" : "面板拒绝") },
        });
        UI.toast(approve ? "已批准并提交投递" : "已拒绝该回复", "ok");
        await load();
      } catch (err) {
        UI.toast("审批失败：" + err.message, "danger");
        btn.disabled = false;
      }
    }

    UI.setupShell(load);
    load();
  };

  // ==================== 7. 成长审批 ====================
  Pages.growth = function mountGrowth(root) {
    root.innerHTML = '<div id="gr-body"></div>';

    async function load() {
      const body = root.querySelector("#gr-body");
      UI.renderLoading(body, "正在加载成长候选…");
      try {
        const data = await UI.api("/api/growth/pending");
        const pending = data.growth || [];
        const history = data.history || [];

        body.innerHTML =
          '<div class="card"><div class="card-header"><div><h2 class="card-title">待审批的成长候选（' + pending.length + '）</h2><p class="card-desc">涉及长期偏好、信念或人设演化的变更必须经主人批准后生效。</p></div></div>' +
          (pending.length === 0
            ? UI.renderEmpty("当前没有待审批的成长候选", "当自我反思提出新的成长提案时，会在此等待主人确认。")
            : '<div class="stack">' +
              pending
                .map(
                  (g) =>
                    '<div class="card" style="margin-bottom:0">' +
                    '<div class="row-between"><div class="row">' + UI.badge(g.kind || "growth", "info") + UI.badge("待审批", "warn") + ' <span class="mono muted">' + UI.esc(g.id) + "</span></div>" +
                    '<span class="mono muted">' + UI.fmtTime(g.created_at) + "</span></div>" +
                    '<div class="quote-box">' + UI.esc(g.candidate) + "</div>" +
                    '<div class="muted">门槛说明：' + UI.esc(g.gate || "—") + "</div>" +
                    '<div class="chip-list" style="margin:8px 0">' + ((g.evidence || []).map((e) => '<span class="chip mono">' + UI.esc(e) + "</span>").join("") || '<span class="muted">无证据 ID</span>') + "</div>" +
                    '<div class="row"><input class="input" style="max-width:240px" placeholder="审批理由（可选）" data-gr-reason="' + UI.esc(g.id) + '">' +
                    '<button class="btn btn-primary btn-sm" type="button" data-gr-ok="' + UI.esc(g.id) + '">批准成长</button>' +
                    '<button class="btn btn-danger btn-sm" type="button" data-gr-no="' + UI.esc(g.id) + '">拒绝</button></div></div>'
                )
                .join("") +
              "</div>") +
          "</div>" +
          '<div class="card"><div class="card-header"><div><h2 class="card-title">历史成长决定（' + history.length + "）</h2></div></div>" +
          (history.length === 0
            ? UI.renderEmpty("暂无历史成长决定", "")
            : '<div class="table-wrap"><table class="data-table"><thead><tr><th>时间</th><th>类别</th><th>候选内容</th><th>结果</th><th>理由</th></tr></thead><tbody>' +
              history
                .map(
                  (g) =>
                    '<tr><td class="mono">' + UI.fmtTime(g.decided_at || g.created_at) + "</td><td>" + UI.badge(g.kind, "neutral") + '</td><td class="cell-text">' + UI.esc(g.candidate) + "</td><td>" +
                    UI.badge(g.status === "approved" ? "已批准" : "已拒绝", g.status === "approved" ? "ok" : "neutral") +
                    "</td><td>" + UI.esc(g.decision_reason || "—") + "</td></tr>"
                )
                .join("") +
              "</tbody></table></div>") +
          "</div>" +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-gr-ok]").forEach((btn) => btn.addEventListener("click", () => decideGrowth(btn.dataset.grOk, true, btn)));
        body.querySelectorAll("[data-gr-no]").forEach((btn) => btn.addEventListener("click", () => decideGrowth(btn.dataset.grNo, false, btn)));
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    async function decideGrowth(id, ok, btn) {
      const input = root.querySelector('[data-gr-reason="' + CSS.escape(id) + '"]');
      const reason = input ? input.value.trim() : "";
      btn.disabled = true;
      try {
        await UI.api("/api/growth/" + encodeURIComponent(id) + "/" + (ok ? "approve" : "reject"), {
          method: "POST",
          body: { reason: reason || (ok ? "证据充分，批准" : "暂不采纳") },
        });
        UI.toast(ok ? "已批准成长候选" : "已拒绝成长候选", "ok");
        await load();
      } catch (err) {
        UI.toast("审批失败：" + err.message, "danger");
        btn.disabled = false;
      }
    }

    UI.setupShell(load);
    load();
  };
})(typeof window !== "undefined" ? window : globalThis);
