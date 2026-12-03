// 公共客户端、状态格式化、鉴权弹窗、Toast 与统一错误处理。
(function (global) {
  "use strict";

  const TOKEN_KEY = "fish_operator_token";
  let autoTimer = null;
  let activeLoader = null;

  function getStoredToken() {
    try {
      return (global.sessionStorage && global.sessionStorage.getItem(TOKEN_KEY)) || "";
    } catch (_) {
      return "";
    }
  }

  function setStoredToken(token) {
    try {
      if (!global.sessionStorage) return;
      if (token) global.sessionStorage.setItem(TOKEN_KEY, token.trim());
      else global.sessionStorage.removeItem(TOKEN_KEY);
    } catch (_) {}
  }

  function esc(v) {
    return String(v == null ? "" : v)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function fmtTime(raw) {
    if (!raw) return "无记录";
    const d = new Date(raw);
    if (Number.isNaN(d.getTime()) || d.getUTCFullYear() < 1971) return "无记录";
    const pad = (n) => String(n).padStart(2, "0");
    return (
      d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate()) + " " +
      pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds())
    );
  }

  function fmtNum(v) {
    if (v == null || Number.isNaN(Number(v))) return "未知";
    return Number(v).toLocaleString("en-US");
  }

  function fmtMoney(amount, currency) {
    const cur = currency || "CNY";
    return cur + " " + Number(amount || 0).toFixed(4);
  }

  // 与后端用量边界口径保持完全一致：严格区分全缺失(未知)、明确 0、部分已知、缺缓存明细区间。
  function formatTokenMetric(totalCalls, knownCalls, value) {
    const total = Number(totalCalls || 0);
    const known = Number(knownCalls || 0);
    if (!total) return "—";
    if (!known) return "未知";
    const formatted = Number.isFinite(Number(value)) ? Number(value).toLocaleString("en-US") : "0";
    if (known < total) return formatted + "（部分）";
    return formatted;
  }

  function formatEstimate(estimate) {
    if (!estimate) return "未配置报价";
    const currency = estimate.currency || "CNY";
    if (estimate.status === "unpriced") return "未配置报价";
    if (estimate.status === "no_usage") return "暂无用量";
    if (estimate.status === "unknown_usage") return "暂无可估算用量";
    const amount = Number.isFinite(estimate.total_cost) ? estimate.total_cost.toFixed(4) : "0.0000";
    const minAmt = Number.isFinite(estimate.min_total_cost) ? estimate.min_total_cost.toFixed(4) : amount;
    const maxAmt = Number.isFinite(estimate.max_total_cost) ? estimate.max_total_cost.toFixed(4) : amount;
    const hasRange = Number.isFinite(estimate.min_total_cost) && Number.isFinite(estimate.max_total_cost) &&
      estimate.max_total_cost > estimate.min_total_cost;
    if (estimate.status === "partial") {
      const hasGap = (estimate.unpriced_calls || 0) > 0 || (estimate.unknown_usage_calls || 0) > 0;
      if (hasRange && !hasGap) return currency + " " + minAmt + " ~ " + maxAmt + "（缺缓存明细）";
      if (hasRange && hasGap) return "≥ " + currency + " " + minAmt + " ~ " + maxAmt + "（部分）";
      return "≥ " + currency + " " + amount + "（部分）";
    }
    return currency + " " + amount;
  }

  function badge(text, tone) {
    const cls = tone ? "badge badge-" + tone : "badge badge-neutral";
    return '<span class="' + cls + '"><span class="dot"></span>' + esc(text) + "</span>";
  }

  function channelLabel(ch) {
    const map = {
      live: "B站直播",
      comment: "B站评论",
      dm: "B站私信",
      qq: "QQ",
      qq_private: "QQ私聊",
      qq_group: "QQ群聊",
      operator: "主人控制",
      system: "系统",
    };
    return map[ch] || ch || "未知通道";
  }

  function scopeBadge(scope) {
    if (scope === "user_private") return badge("私密 user_private", "warn");
    if (scope === "room") return badge("房间 room", "info");
    if (scope === "public") return badge("公开 public", "ok");
    if (scope === "system") return badge("系统 system", "neutral");
    return badge(scope || "未知", "neutral");
  }

  function actionStatusBadge(act) {
    const st = act.status || "";
    const rk = act.receipt_kind || "none";
    if (st === "acked") {
      if (rk === "dry_run") return badge("模拟已确认 (Dry-Run)", "warn");
      if (rk === "real") return badge("平台已确认", "ok");
      return badge("已记账（无回执）", "warn");
    }
    if (st === "waiting_approval") {
      if (act.approval_bucket === "historical") return badge("历史待审", "neutral");
      return badge("当前待审批", "warn");
    }
    if (st === "rejected") return badge("已拒绝", "neutral");
    if (st === "retry_wait") return badge("退避重试中", "warn");
    if (st === "unknown") return badge("结果待确认", "danger");
    if (st === "dead") return badge("发送失败", "danger");
    if (st === "sending") return badge("发送中", "info");
    if (st === "committed" || st === "proposed" || st === "validated") return badge("待发送", "info");
    return badge(st || "未知", "neutral");
  }

  function modalityBadge(state) {
    if (state === "available") return badge("正常", "ok");
    if (state === "running") return badge("处理中", "info");
    if (state === "pending" || state === "starting") return badge("等待中", "info");
    if (state === "disabled") return badge("未开启", "neutral");
    if (state === "unavailable" || state === "degraded") return badge("不可用/降级", "danger");
    return badge(state || "未知", "neutral");
  }

  // 概览与主人控制台共用开关。运行状态和下次启动沿用的选择分别展示。
  function bindWatchModalities(root, reload) {
    const views = Array.from(root.querySelectorAll("[data-watch-modality]"), (box) => {
      const modality = box.dataset.watchModality;
      const label = modality === "vision" ? "视觉" : "语音识别（ASR）";
      box.innerHTML =
        '<div class="kv-key">' + label + '</div><div class="row-between">' +
        '<span data-state></span><button type="button" class="btn btn-sm" role="switch" aria-label="' +
        label + '" aria-checked="false" disabled>加载中</button></div>' +
        '<div class="muted" data-note></div><div class="muted mono" data-time></div>';
      const view = { modality, label, prefix: modality === "vision" ? "vision" : "audio",
        btn: box.querySelector("button"), state: box.querySelector("[data-state]"),
        note: box.querySelector("[data-note]"), time: box.querySelector("[data-time]") };
      view.btn.addEventListener("click", () => toggle(view));
      return view;
    });
    let current = {};
    let saving = false;

    function render(data) {
      current = data;
      const watch = data.watch || {};
      for (const view of views) {
        const { btn, prefix } = view;
        const enabled = watch[prefix + "_enabled"] === true;
        const supported = data.watch_modality_control_available === true;
        const canEnable = watch[prefix + "_can_enable"] === true;
        btn.setAttribute("aria-checked", String(enabled));
        btn.textContent = enabled ? "关闭" : "开启";
        btn.disabled = saving || !supported || (!enabled && !canEnable);
        const state = watch[prefix + "_state"];
        view.state.innerHTML = enabled && watch.running === false && state !== "unavailable"
          ? badge("等待看播启动", "neutral") : modalityBadge(state);
        view.note.textContent = !supported ? "当前模式未提供此开关。" :
          watch[prefix + "_error"] || (!enabled && !canEnable ? "当前配置未启用此功能。" : "");
        view.note.hidden = !view.note.textContent;
        const last = watch["last_" + prefix + "_at"];
        view.time.textContent = last ? "最近观察 " + fmtTime(last) : "";
        view.time.hidden = !last;
      }
    }

    async function toggle(view) {
      if (saving || view.btn.disabled) return;
      const enabled = current.watch[view.prefix + "_enabled"] !== true;
      saving = true;
      render(current);
      try {
        const result = await api("/api/operator/watch/modality", {
          method: "POST", body: { modality: view.modality, enabled }
        });
        if (result.watch) render(Object.assign({}, current, { watch: result.watch }));
        toast(view.label + (enabled ? "已开启" : "已关闭"), "ok");
      } catch (err) {
        toast(err.message, "danger");
      } finally {
        // 操作失败或其他页面同时修改时，同样从后台重新读取最终选择。
        try { await reload(); } finally { saving = false; render(current); }
      }
    }
    return render;
  }

  function injectionKindLabel(kind) {
    if (kind === "tone") return "临时语气";
    if (kind === "instruction") return "临时指令";
    if (kind === "situation") return "临时情境";
    return kind || "未知";
  }

  function toast(message, tone) {
    const stack = document.getElementById("toast-stack");
    if (!stack) return;
    const el = document.createElement("div");
    el.className = "toast " + (tone || "ok");
    el.setAttribute("role", "status");
    el.textContent = message;
    stack.appendChild(el);
    setTimeout(() => {
      if (el.parentNode) el.parentNode.removeChild(el);
    }, 3600);
  }

  class APIError extends Error {
    constructor(status, code, message) {
      super(message || code || ("HTTP " + status));
      this.status = status;
      this.code = code || "";
    }
  }

  async function api(path, opts) {
    const options = Object.assign({ method: "GET", headers: {} }, opts || {});
    const headers = Object.assign({}, options.headers);
    const token = getStoredToken();
    if (token && !headers["X-Operator-Token"]) {
      headers["X-Operator-Token"] = token;
    }
    if (options.body && typeof options.body === "object" && !(options.body instanceof FormData)) {
      headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(options.body);
    }
    options.headers = headers;
    let res;
    try {
      res = await fetch(path, options);
    } catch (netErr) {
      throw new APIError(0, "network_error", "无法连接到服务，请检查 fishd 是否仍在运行。");
    }
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : {};
    } catch (_) {
      data = { raw: text };
    }
    if (!res.ok) {
      const code = (data && data.error) || "";
      const codeMap = {
        explanation_not_found: "未找到对应的上下文快照或回复依据，请确认 Snapshot ID / Action ID 是否正确。",
        snapshot_id_or_action_id_required: "请输入 Snapshot ID 或 Action ID 后再查询。",
        memory_not_found: "未找到该条长期记忆记录。",
        private_scope_requires_explicit_opt_in: "该条记忆属于私密作用域（user_private），请先勾选「包含私密」开关后再查看。",
        archive_confirmation_required: "归档记忆需要明确确认后才能提交。",
        knowledge_not_found: "未找到该条梗库记录。",
        knowledge_unavailable: "当前未配置知识目录，无法读写梗库。",
        status_unavailable: "无法读取服务运行状态，请稍后重试。",
        actions_unavailable: "无法读取动作账本，请稍后重试。",
        events_unavailable: "无法读取消息事件列表，请稍后重试。",
        watch_control_unavailable: "当前运行模式未装配看播启停控制。",
        watch_start_failed: "启动看直播失败，请检查直播间与凭据配置。",
        watch_stop_failed: "停止看直播失败。",
        shutdown_unavailable: "当前运行模式未装配一键关闭控制。",
        shutdown_confirmation_required: "关闭 fishd 需要明确确认后才能执行。",
      };
      const msg =
        (data && data.message) ||
        codeMap[code] ||
        (res.status === 401
          ? "权限不足或访问凭据（Token）无效，请点击「设置访问 Token」后重试。"
          : res.status === 403
          ? "禁止访问该资源或缺少显式授权。"
          : code
          ? "请求失败：" + code + "（HTTP " + res.status + "）"
          : "请求失败（HTTP " + res.status + "）");
      throw new APIError(res.status, code, msg);
    }
    return data;
  }

  function renderErrorCard(container, err, retryFn) {
    if (!container) return;
    const isAuth = err && (err.status === 401 || err.status === 403);
    const title = isAuth ? "权限不足（HTTP " + err.status + "）" : "加载失败";
    const desc = (err && err.message) || "发生未知错误";
    const nextURL = "/login?next=" + encodeURIComponent((global.location && (global.location.pathname + global.location.search)) || "/");
    container.innerHTML =
      '<div class="alert alert-danger" role="alert">' +
      '<div><strong>' + esc(title) + '</strong><div class="muted" style="color:inherit;margin-top:4px">' + esc(desc) + "</div></div>" +
      '<div class="row">' +
      (isAuth ? '<a class="btn btn-sm" href="' + nextURL + '">前往登录页</a><button class="btn btn-sm" type="button" id="err-auth-btn">设置访问 Token</button>' : "") +
      '<button class="btn btn-sm btn-primary" type="button" id="err-retry-btn">重试</button>' +
      "</div></div>";
    const retryBtn = container.querySelector("#err-retry-btn");
    if (retryBtn && retryFn) retryBtn.addEventListener("click", retryFn);
    const authBtn = container.querySelector("#err-auth-btn");
    if (authBtn) authBtn.addEventListener("click", () => openTokenModal(retryFn));
  }

  function renderLoading(container, label) {
    if (!container) return;
    container.innerHTML = '<div class="loading-state" role="status">' + esc(label || "正在加载最新数据…") + "</div>";
  }

  function renderEmpty(title, desc) {
    return '<div class="empty-state"><strong>' + esc(title) + "</strong><div>" + esc(desc || "") + "</div></div>";
  }

  function renderDiagnostics(data, summaryText) {
    return (
      '<details class="diag-box"><summary>' +
      esc(summaryText || "展开原始 JSON 诊断数据") +
      "</summary><pre>" +
      esc(JSON.stringify(data, null, 2)) +
      "</pre></details>"
    );
  }

  function openModal(title, bodyHTML, footerHTML, onMount) {
    const backdrop = document.getElementById("app-modal");
    if (!backdrop) return;
    backdrop.querySelector("#modal-title").textContent = title;
    const body = backdrop.querySelector("#modal-body");
    const foot = backdrop.querySelector("#modal-foot");
    body.innerHTML = bodyHTML || "";
    foot.innerHTML = footerHTML || '<button class="btn" type="button" data-close-modal>关闭</button>';
    backdrop.hidden = false;
    backdrop.querySelectorAll("[data-close-modal]").forEach((btn) => {
      btn.addEventListener("click", closeModal);
    });
    if (onMount) onMount(body, foot);
    const firstInput = body.querySelector("input, select, textarea, button");
    if (firstInput) firstInput.focus();
  }

  function closeModal() {
    const backdrop = document.getElementById("app-modal");
    if (backdrop) backdrop.hidden = true;
  }

  function openTokenModal(onSaved) {
    const current = getStoredToken();
    openModal(
      "设置运维访问 Token",
      '<p class="muted" style="margin-top:0">仅保存在当前浏览器会话（sessionStorage）的请求头中，不会写入页面日志或后端文件。若本机未启用 Token 可留空。</p>' +
        '<div class="field"><label for="modal-token-input">X-Operator-Token</label>' +
        '<input id="modal-token-input" class="input mono" type="password" value="' + esc(current) + '" placeholder="输入 FISH_OPERATOR_TOKEN"></div>',
      '<button class="btn" type="button" id="modal-token-clear">清除</button>' +
        '<button class="btn" type="button" data-close-modal>取消</button>' +
        '<button class="btn btn-primary" type="button" id="modal-token-save">保存并重试</button>',
      (body, foot) => {
        foot.querySelector("#modal-token-clear").addEventListener("click", () => {
          setStoredToken("");
          closeModal();
          toast("已清除本地 Token", "warn");
          if (onSaved) onSaved();
        });
        foot.querySelector("#modal-token-save").addEventListener("click", () => {
          const val = body.querySelector("#modal-token-input").value.trim();
          setStoredToken(val);
          closeModal();
          toast("已更新访问 Token", "ok");
          if (onSaved) onSaved();
        });
      }
    );
  }

  function updateGlobalChrome(overview) {
    const pill = document.getElementById("topbar-runtime-pill");
    if (pill && overview) {
      const modeText = overview.dry_run ? "影子模式" : "正式投递";
      const runText = overview.paused ? "已暂停" : "运行中";
      pill.innerHTML =
        badge(modeText, overview.dry_run ? "warn" : "ok") +
        " " +
        badge(runText, overview.paused ? "warn" : "ok");
    }
    const navBadge = document.getElementById("nav-approvals-badge");
    if (navBadge && overview) {
      const count = Number(overview.pending_current != null ? overview.pending_current : overview.pending_approvals || 0);
      if (count > 0) {
        navBadge.textContent = String(count);
        navBadge.hidden = false;
      } else {
        navBadge.hidden = true;
      }
    }
  }

  function setupShell(loadFn) {
    activeLoader = loadFn;
    const sidebar = document.getElementById("app-sidebar");
    const backdrop = document.getElementById("sidebar-backdrop");
    const menuBtn = document.getElementById("menu-toggle-btn");
    const closeBtn = document.getElementById("nav-close-btn");

    const setMenu = (open) => {
      if (!sidebar || !backdrop) return;
      sidebar.classList.toggle("open", open);
      backdrop.classList.toggle("open", open);
      if (menuBtn) menuBtn.setAttribute("aria-expanded", open ? "true" : "false");
    };
    if (menuBtn) menuBtn.addEventListener("click", () => setMenu(!sidebar.classList.contains("open")));
    if (closeBtn) closeBtn.addEventListener("click", () => setMenu(false));
    if (backdrop) backdrop.addEventListener("click", () => setMenu(false));

    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") {
        closeModal();
        setMenu(false);
      }
    });

    const modalBackdrop = document.getElementById("app-modal");
    if (modalBackdrop) {
      modalBackdrop.addEventListener("click", (e) => {
        if (e.target === modalBackdrop) closeModal();
      });
    }

    const refreshBtn = document.getElementById("topbar-refresh-btn");
    if (refreshBtn) refreshBtn.addEventListener("click", () => activeLoader && activeLoader());

    const tokenBtn = document.getElementById("topbar-token-btn");
    if (tokenBtn) tokenBtn.addEventListener("click", () => openTokenModal(() => activeLoader && activeLoader()));

    const logoutBtn = document.getElementById("topbar-logout-btn");
    if (logoutBtn) {
      logoutBtn.addEventListener("click", async () => {
        logoutBtn.disabled = true;
        stopAutoRefresh();
        setStoredToken("");
        try {
          await api("/api/auth/logout", { method: "POST" });
        } catch (_) {}
        if (global.location) global.location.assign("/login");
      });
    }

    const autoChk = document.getElementById("topbar-auto-refresh");
    if (autoChk) {
      autoChk.addEventListener("change", () => {
        if (autoTimer) {
          clearInterval(autoTimer);
          autoTimer = null;
        }
        if (autoChk.checked) {
          autoTimer = setInterval(() => activeLoader && activeLoader({ silent: true }), 15000);
          toast("已开启 15 秒自动刷新", "ok");
        }
      });
    }
  }

  function stopAutoRefresh() {
    if (autoTimer) {
      clearInterval(autoTimer);
      autoTimer = null;
    }
    const autoChk = document.getElementById("topbar-auto-refresh");
    if (autoChk) autoChk.checked = false;
  }

  function openShutdownModal(onShutdownStarted) {
    openModal(
      "确认一键关闭 fishd",
      '<div class="alert alert-danger"><strong>危险操作提示：</strong>确认后将先暂停新的自动回复、记录审计日志、排空进行中的任务，并优雅关闭 Web 面板与所有通道。<br>服务退出后无法从网页重新启动，需要再次运行启动脚本或命令。</div>' +
        '<div class="field"><label for="shutdown-reason">关闭原因（可选，写入审计日志）</label>' +
        '<input id="shutdown-reason" class="input" placeholder="例如：本场直播结束 / 临时维护"></div>',
      '<button class="btn" type="button" data-close-modal>取消</button>' +
        '<button class="btn btn-danger" type="button" id="confirm-shutdown-btn">确认关闭 fishd</button>',
      (body, foot) => {
        const btn = foot.querySelector("#confirm-shutdown-btn");
        btn.addEventListener("click", async () => {
          btn.disabled = true;
          const reason = body.querySelector("#shutdown-reason").value.trim() || "web_panel_shutdown";
          try {
            const res = await api("/api/operator/shutdown", {
              method: "POST",
              body: { confirmed: true, reason },
            });
            stopAutoRefresh();
            closeModal();
            toast(res.message || "已触发 fishd 优雅关闭", "warn");
            if (onShutdownStarted) onShutdownStarted(res);
          } catch (err) {
            toast("关闭失败：" + err.message, "danger");
            btn.disabled = false;
          }
        });
      }
    );
  }

  function qs() {
    return new URLSearchParams(global.location ? global.location.search : "");
  }

  global.FishUI = {
    api,
    APIError,
    esc,
    fmtTime,
    fmtNum,
    fmtMoney,
    formatTokenMetric,
    formatEstimate,
    badge,
    channelLabel,
    scopeBadge,
    actionStatusBadge,
    modalityBadge,
    bindWatchModalities,
    injectionKindLabel,
    toast,
    renderErrorCard,
    renderLoading,
    renderEmpty,
    renderDiagnostics,
    openModal,
    closeModal,
    openTokenModal,
    openShutdownModal,
    stopAutoRefresh,
    updateGlobalChrome,
    setupShell,
    qs,
  };
  // 兼容已有脚本与单测对全局 api/formatTokenMetric 的直接调用。
  global.api = api;
  global.formatTokenMetric = formatTokenMetric;
  global.formatEstimate = formatEstimate;
})(typeof window !== "undefined" ? window : globalThis);
