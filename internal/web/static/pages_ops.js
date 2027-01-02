// 记忆与观众档案、梗库管理、自我状态、审计日志、账号与通道、主人控制与临时注入。
(function (global) {
  "use strict";
  const UI = global.FishUI;
  const Pages = (global.FishPages = global.FishPages || {});

  // ==================== 8. 长期记忆与观众档案 ====================
  Pages.memory = function mountMemory(root) {
    const qsp = UI.qs();
    let activeTab = qsp.get("tab") === "viewers" ? "viewers" : "memory";
    let memOffset = 0;
    let viewerOffset = 0;
    const pageSize = 20;

    root.innerHTML =
      '<div class="tabs" role="tablist">' +
      '<button class="tab-btn' + (activeTab === "memory" ? " active" : "") + '" type="button" role="tab" data-tab="memory">长期记忆</button>' +
      '<button class="tab-btn' + (activeTab === "viewers" ? " active" : "") + '" type="button" role="tab" data-tab="viewers">观众档案</button>' +
      "</div>" +
      '<div class="filter-bar">' +
      '<div class="field grow"><label for="mem-q">搜索内容 / 昵称 / ID</label><input id="mem-q" class="input" value="' + UI.esc(qsp.get("q") || "") + '" placeholder="关键词搜索"></div>' +
      '<div class="field" id="mem-kind-wrap"><label for="mem-kind">记忆类别</label><select id="mem-kind" class="select">' +
      '<option value="">全部类别</option><option value="fact">fact 事实</option><option value="preference">preference 偏好</option><option value="episode">episode 片段</option><option value="relationship">relationship 关系</option><option value="claim">claim 未证实</option><option value="alias">alias 称呼(受保护)</option><option value="boundary">boundary 边界(受保护)</option><option value="commitment">commitment 承诺(受保护)</option><option value="core">core 核心(受保护)</option>' +
      "</select></div>" +
      '<div class="field" id="mem-status-wrap"><label for="mem-status">状态</label><select id="mem-status" class="select"><option value="">全部状态</option><option value="active">active 活跃</option><option value="archived">archived 已归档</option><option value="revoked">revoked 已撤销</option></select></div>' +
      '<div class="field"><label for="mem-scope">可见范围</label><select id="mem-scope" class="select"><option value="">全部允许范围</option><option value="public">public 公开</option><option value="room">room 房间</option><option value="user_private">user_private 私密</option></select></div>' +
      '<div class="field"><label for="mem-thread">场景 Thread ID</label><input id="mem-thread" class="input mono" value="' + UI.esc(qsp.get("thread_id") || "") + '" placeholder="如 live:100"></div>' +
      '<div class="field"><label for="mem-owner">观众 UID</label><input id="mem-owner" class="input mono" value="' + UI.esc(qsp.get("owner_id") || "") + '" placeholder="UID"></div>' +
      '<label class="checkbox-label"><input type="checkbox" id="mem-private"> 包含私密（user_private）</label>' +
      '<button class="btn btn-primary" type="button" id="mem-search-btn">查询</button>' +
      "</div>" +
      '<div id="mem-body"></div>';

    function syncTabUI() {
      root.querySelectorAll("[data-tab]").forEach((b) => b.classList.toggle("active", b.dataset.tab === activeTab));
      root.querySelector("#mem-kind-wrap").hidden = activeTab !== "memory";
      root.querySelector("#mem-status-wrap").hidden = activeTab !== "memory";
    }

    async function load() {
      syncTabUI();
      if (activeTab === "memory") await loadMemories();
      else await loadViewers();
    }

    async function loadMemories() {
      const body = root.querySelector("#mem-body");
      UI.renderLoading(body, "正在检索长期记忆…");
      const params = new URLSearchParams({ limit: String(pageSize), offset: String(memOffset) });
      const q = root.querySelector("#mem-q").value.trim();
      const kind = root.querySelector("#mem-kind").value;
      const status = root.querySelector("#mem-status").value;
      const scope = root.querySelector("#mem-scope").value;
      const tid = root.querySelector("#mem-thread").value.trim();
      const owner = root.querySelector("#mem-owner").value.trim();
      const incPriv = root.querySelector("#mem-private").checked;
      if (q) params.set("q", q);
      if (kind) params.set("kind", kind);
      if (status) params.set("status", status);
      if (scope) params.set("scope", scope);
      if (tid) params.set("thread_id", tid);
      if (owner) params.set("owner_id", owner);
      if (incPriv) params.set("include_private", "true");
      try {
        const data = await UI.api("/api/memory?" + params.toString());
        const items = data.items || [];
        const total = data.total || 0;
        const noteHTML = data.isolation_note
          ? '<div class="alert alert-warn">' + UI.esc(data.isolation_note) + "</div>"
          : !incPriv
          ? '<div class="alert" style="background:var(--surface-subtle)">公私隔离已在后台查询层启用：当前列表默认不含 <span class="mono">user_private</span> 私密记忆。</div>'
          : '<div class="alert alert-warn">已显式开启私密范围查看，请勿将 <span class="mono">user_private</span> 内容复制到公开场景。</div>';

        if (items.length === 0) {
          body.innerHTML = noteHTML + UI.renderEmpty("没有匹配的长期记忆", "可调整筛选条件、清空关键词或检查私密范围开关。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          noteHTML +
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>类别与状态</th><th>可见范围 / 主体</th><th>记忆内容</th><th>强度与更新时间</th><th>操作</th>" +
          "</tr></thead><tbody>" +
          items
            .map(
              (m) =>
                "<tr>" +
                '<td><div class="row">' +
                UI.badge(m.kind, "info") +
                UI.badge(m.status === "active" ? "活跃" : m.status === "archived" ? "已归档" : m.status, m.status === "active" ? "ok" : "neutral") +
                "</div>" +
                (m.protected ? '<div class="muted" style="margin-top:4px">受核心规则保护</div>' : "") +
                "</td>" +
                "<td>" + UI.scopeBadge(m.scope) +
                '<div class="mono muted" style="margin-top:4px">UID: ' + UI.esc(m.owner_id || "通用") + "</div>" +
                '<div class="mono muted">场景: ' + UI.esc(m.thread_id || "跨房间主体") + "</div></td>" +
                '<td class="cell-text">' + UI.esc(m.content) + '<div class="mono muted" style="margin-top:4px">' + UI.esc(m.id) + "</div></td>" +
                '<td class="mono">强度 ' + Number(m.strength || 0).toFixed(2) + " · 访问 " + UI.fmtNum(m.access_count || 0) +
                '<div class="muted">' + UI.fmtTime(m.updated_at) + "</div></td>" +
                '<td><div class="cell-actions">' +
                '<button class="btn btn-sm" type="button" data-mem-detail="' + UI.esc(m.id) + '">详情与证据</button>' +
                (m.status === "active"
                  ? '<button class="btn btn-sm btn-warn" type="button" data-mem-archive="' + UI.esc(m.id) + '">归档</button>'
                  : "") +
                "</div></td></tr>"
            )
            .join("") +
          "</tbody></table></div>" +
          renderPagination(total, memOffset, pageSize, "mem") +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-mem-detail]").forEach((btn) => {
          btn.addEventListener("click", () => openMemoryDetail(btn.dataset.memDetail, incPriv));
        });
        body.querySelectorAll("[data-mem-archive]").forEach((btn) => {
          btn.addEventListener("click", () => {
            const target = items.find((x) => x.id === btn.dataset.memArchive);
            if (target) openArchiveConfirm(target);
          });
        });
        bindPagination(body, "mem", memOffset, pageSize, total, (next) => {
          memOffset = next;
          loadMemories();
        });
      } catch (err) {
        UI.renderErrorCard(body, err, loadMemories);
      }
    }

    async function openMemoryDetail(id, incPriv) {
      UI.openModal("记忆详情 · " + id, '<div class="loading-state">正在读取来源与证据…</div>', '<button class="btn" type="button" data-close-modal>关闭</button>');
      try {
        const data = await UI.api("/api/memory/" + encodeURIComponent(id) + (incPriv ? "?include_private=true" : ""));
        const m = data.item;
        const evs = data.evidence || [];
        const srcEvents = data.source_events || [];
        const evHTML = evs.length
          ? evs
              .map(
                (e) =>
                  '<div class="quote-box"><div><strong>引用：</strong>' + UI.esc(e.quote || "—") + '</div><div class="muted mono">事件 ' +
                  UI.esc(e.event_id || "—") + " · 方法 " + UI.esc(e.method || "—") + " · " + UI.fmtTime(e.created_at) + "</div></div>"
              )
              .join("")
          : '<div class="muted">暂无 memory_evidence 明细记录。</div>';
        const srcHTML = srcEvents.length
          ? srcEvents
              .map(
                (se) =>
                  '<div class="kv-item"><div class="kv-key mono">' + UI.esc(se.event_id) + " · " + UI.esc(se.actor_name || se.actor_id) + " · " + UI.fmtTime(se.occurred_at) + '</div><div class="kv-val">' + UI.esc(se.text) + "</div></div>"
              )
              .join("")
          : '<div class="muted">未查到对应原文事件或来源事件 ID 为空。</div>';
        UI.openModal(
          "记忆详情 · " + m.id,
          '<div class="row" style="margin-bottom:10px">' + UI.badge(m.kind, "info") + " " + UI.badge(m.status, m.status === "active" ? "ok" : "neutral") + " " + UI.scopeBadge(m.scope) + "</div>" +
            '<div class="quote-box">' + UI.esc(m.content) + "</div>" +
            '<div class="kv-grid">' +
            '<div class="kv-item"><div class="kv-key">权威层级</div><div class="kv-val mono">' + UI.esc(m.authority) + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">重要性 / 置信度 / 强度</div><div class="kv-val mono">' + Number(m.importance || 0).toFixed(2) + " / " + Number(m.confidence || 0).toFixed(2) + " / " + Number(m.strength || 0).toFixed(2) + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">观众 UID</div><div class="kv-val mono">' + UI.esc(m.owner_id || "—") + "</div></div>" +
            '<div class="kv-item"><div class="kv-key">所属场景</div><div class="kv-val mono">' + UI.esc(m.thread_id || "跨房间主体") + "</div></div>" +
            "</div>" +
            '<h4 style="margin:14px 0 6px">提炼证据（memory_evidence）</h4>' + evHTML +
            '<h4 style="margin:14px 0 6px">关联原消息</h4><div class="stack">' + srcHTML + "</div>" +
            UI.renderDiagnostics(data, "展开记忆原始 JSON"),
          (m.status === "active" ? '<button class="btn btn-warn" type="button" id="detail-archive-btn">归档此条记忆</button>' : "") +
            '<button class="btn" type="button" data-close-modal>关闭</button>',
          (_, foot) => {
            const btn = foot.querySelector("#detail-archive-btn");
            if (btn) btn.addEventListener("click", () => openArchiveConfirm(m));
          }
        );
      } catch (err) {
        UI.toast("加载记忆详情失败：" + err.message, "danger");
      }
    }

    function openArchiveConfirm(m) {
      UI.openModal(
        "确认归档长期记忆",
        '<div class="alert alert-warn">归档后该条记忆将标记为 <span class="mono">archived</span> 并立即退出正常召回，操作会写入审计日志。' +
          (m.protected ? "<br><strong>提示：该类别属于边界/承诺/核心/称呼，受核心规则保护，后台只会按规则降低强度。</strong>" : "") +
          "</div>" +
          '<div class="quote-box">' + UI.esc(m.content) + "</div>" +
          '<div class="field"><label for="arch-reason">归档原因（写入审计日志）</label><input id="arch-reason" class="input" placeholder="如：信息已过时 / 误提取"></div>',
        '<button class="btn" type="button" data-close-modal>取消</button>' +
          '<button class="btn btn-danger" type="button" id="confirm-arch-btn">确认归档</button>',
        (body, foot) => {
          const btn = foot.querySelector("#confirm-arch-btn");
          btn.addEventListener("click", async () => {
            btn.disabled = true;
            try {
              const res = await UI.api("/api/memory/" + encodeURIComponent(m.id) + "/archive", {
                method: "POST",
                body: { confirmed: true, reason: body.querySelector("#arch-reason").value.trim() || "运维面板手动归档" },
              });
              UI.closeModal();
              UI.toast(res.message || "已归档", res.archived ? "ok" : "warn");
              await loadMemories();
            } catch (err) {
              UI.toast("归档失败：" + err.message, "danger");
              btn.disabled = false;
            }
          });
        }
      );
    }

    async function loadViewers() {
      const body = root.querySelector("#mem-body");
      UI.renderLoading(body, "正在加载观众档案…");
      const params = new URLSearchParams({ limit: String(pageSize), offset: String(viewerOffset) });
      const q = root.querySelector("#mem-q").value.trim();
      const scope = root.querySelector("#mem-scope").value;
      const tid = root.querySelector("#mem-thread").value.trim();
      const owner = root.querySelector("#mem-owner").value.trim();
      const incPriv = root.querySelector("#mem-private").checked;
      if (q) params.set("q", q);
      if (scope) params.set("scope", scope);
      if (tid) params.set("thread_id", tid);
      if (owner) params.set("owner_id", owner);
      if (incPriv) params.set("include_private", "true");
      try {
        const data = await UI.api("/api/viewers?" + params.toString());
        const items = data.items || [];
        const total = data.total || 0;
        if (items.length === 0) {
          body.innerHTML = UI.renderEmpty("没有匹配的观众档案", "观众长期互动并提炼稳定事实后，会在此沉淀档案。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>观众 / UID</th><th>可见范围与场景</th><th>摘要与稳定事实</th><th>最近话题</th><th>操作</th>" +
          "</tr></thead><tbody>" +
          items
            .map(
              (v) =>
                "<tr>" +
                '<td><strong>' + UI.esc(v.display_name || v.owner_id) + '</strong><div class="mono muted">' + UI.esc(v.owner_id) + "</div></td>" +
                "<td>" + UI.scopeBadge(v.scope) + '<div class="mono muted" style="margin-top:4px">' + UI.esc(v.thread_id || "跨房间主体") + "</div></td>" +
                '<td class="cell-text">' + UI.esc(v.summary || "—") +
                '<div class="chip-list" style="margin-top:6px">' + (v.stable_facts || []).map((f) => '<span class="chip">' + UI.esc(f) + "</span>").join("") + "</div></td>" +
                '<td><div class="chip-list">' + (v.recent_topics || []).map((t) => '<span class="chip">' + UI.esc(t) + "</span>").join("") + "</div></td>" +
                '<td><div class="cell-actions">' +
                '<a class="btn btn-sm" href="/memory?owner_id=' + encodeURIComponent(v.owner_id) + '">看记忆</a>' +
                '<a class="btn btn-sm" href="/messages?actor_id=' + encodeURIComponent(v.owner_id) + '">看消息</a>' +
                "</div></td></tr>"
            )
            .join("") +
          "</tbody></table></div>" +
          renderPagination(total, viewerOffset, pageSize, "vw") +
          UI.renderDiagnostics(data);

        bindPagination(body, "vw", viewerOffset, pageSize, total, (next) => {
          viewerOffset = next;
          loadViewers();
        });
      } catch (err) {
        UI.renderErrorCard(body, err, loadViewers);
      }
    }

    root.querySelectorAll("[data-tab]").forEach((btn) => {
      btn.addEventListener("click", () => {
        activeTab = btn.dataset.tab;
        load();
      });
    });
    root.querySelector("#mem-search-btn").addEventListener("click", () => {
      memOffset = 0;
      viewerOffset = 0;
      load();
    });
    root.querySelector("#mem-q").addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
        memOffset = 0;
        viewerOffset = 0;
        load();
      }
    });
    UI.setupShell(load);
    load();
  };

  function renderPagination(total, offset, limit, prefix) {
    const page = Math.floor(offset / limit) + 1;
    const pages = Math.max(1, Math.ceil(total / limit));
    return (
      '<div class="pagination">' +
      "<span>共 " + UI.fmtNum(total) + " 条 · 第 " + page + " / " + pages + " 页</span>" +
      '<div class="row">' +
      '<button class="btn btn-sm" type="button" data-prev="' + prefix + '"' + (offset <= 0 ? " disabled" : "") + ">上一页</button>" +
      '<button class="btn btn-sm" type="button" data-next="' + prefix + '"' + (offset + limit >= total ? " disabled" : "") + ">下一页</button>" +
      "</div></div>"
    );
  }

  function bindPagination(container, prefix, offset, limit, total, onChange) {
    const prev = container.querySelector('[data-prev="' + prefix + '"]');
    const next = container.querySelector('[data-next="' + prefix + '"]');
    if (prev) prev.addEventListener("click", () => onChange(Math.max(0, offset - limit)));
    if (next) next.addEventListener("click", () => { if (offset + limit < total) onChange(offset + limit); });
  }

  // ==================== 9. 梗库管理 ====================
  Pages.knowledge = function mountKnowledge(root) {
    let offset = 0;
    const pageSize = 30;
    let knownFiles = ["memes.md", "lore.md", "viewers.md", "games.md", "memes/learned.md"];

    root.innerHTML =
      '<div id="kn-status-banner"></div>' +
      '<div class="filter-bar">' +
      '<div class="field grow"><label for="kn-q">搜索标题 / 别名关键词 / 标签 / 正文</label><input id="kn-q" class="input" placeholder="如：锦鲤、抽卡、抽象"></div>' +
      '<div class="field"><label for="kn-file">知识文件</label><select id="kn-file" class="select"><option value="">全部文件</option></select></div>' +
      '<div class="field"><label for="kn-ch">适用通道</label><select id="kn-ch" class="select"><option value="">全部通道</option><option value="live">live</option><option value="comment">comment</option><option value="dm">dm</option><option value="qq_group">qq_group</option><option value="qq_private">qq_private</option></select></div>' +
      '<div class="field"><label for="kn-vis">可见范围</label><select id="kn-vis" class="select"><option value="">全部</option><option value="public">public 公开</option><option value="private">private 私密</option></select></div>' +
      '<button class="btn btn-primary" type="button" id="kn-search-btn">筛选</button>' +
      '<button class="btn btn-soft" type="button" id="kn-add-btn">+ 新增条目</button>' +
      '<button class="btn" type="button" id="kn-reload-btn">重新加载</button>' +
      "</div>" +
      '<div id="kn-body"></div>';

    async function load() {
      const body = root.querySelector("#kn-body");
      UI.renderLoading(body, "正在加载梗库与知识快照…");
      const params = new URLSearchParams({ limit: String(pageSize), offset: String(offset) });
      [["q", "#kn-q"], ["file", "#kn-file"], ["channel", "#kn-ch"], ["visibility", "#kn-vis"]].forEach(([k, sel]) => {
        const v = root.querySelector(sel).value.trim();
        if (v) params.set(k, v);
      });
      try {
        const data = await UI.api("/api/knowledge?" + params.toString());
        const banner = root.querySelector("#kn-status-banner");
        if (!data.available) {
          banner.innerHTML = '<div class="alert alert-warn">' + UI.esc(data.note || "当前未配置知识目录。") + "</div>";
          body.innerHTML = UI.renderEmpty("梗库未装配", "请检查配置中的 knowledge.dir。") + UI.renderDiagnostics(data);
          return;
        }
        if (Array.isArray(data.files) && data.files.length > 0) {
          knownFiles = Array.from(new Set(knownFiles.concat(data.files))).sort();
          const sel = root.querySelector("#kn-file");
          const prevVal = sel.value;
          sel.innerHTML = '<option value="">全部文件</option>' + knownFiles.map((f) => '<option value="' + UI.esc(f) + '">' + UI.esc(f) + "</option>").join("");
          sel.value = prevVal;
        }
        banner.innerHTML =
          '<div class="alert ' + (data.live_reload ? "alert-ok" : "alert-warn") + '">' +
          '<div><strong>' + (data.live_reload ? "知识召回已开启（支持保存后自动热重载）" : "仅磁盘编辑模式（当前进程未开启知识召回）") + "</strong>" +
          '<div style="margin-top:3px">' + UI.esc(data.note || "") + "</div></div>" +
          '<div class="mono">快照版本 ' + UI.esc((data.revision || "").slice(0, 12) || "—") + " · 共 " + UI.fmtNum(data.total || 0) + " 条</div></div>";

        const items = data.items || [];
        if (items.length === 0) {
          body.innerHTML = UI.renderEmpty("没有匹配的梗库条目", "可以调整筛选条件，或点击「+ 新增条目」录入新梗。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr>' +
          "<th>标题与别名</th><th>文件与来源</th><th>适用通道与可见范围</th><th>接法 / 资料</th><th>操作</th>" +
          "</tr></thead><tbody>" +
          items
            .map(
              (it) =>
                "<tr>" +
                '<td><strong>' + UI.esc(it.title) + '</strong><div class="mono muted">' + UI.esc(it.id) + "</div>" +
                '<div class="chip-list" style="margin-top:4px">' +
                (it.keywords || []).map((k) => '<span class="chip">别名: ' + UI.esc(k) + "</span>").join("") +
                (it.tags || []).map((t) => '<span class="chip">#' + UI.esc(t) + "</span>").join("") +
                "</div></td>" +
                '<td class="mono">' + UI.esc(it.file) + '<div class="muted" style="margin-top:4px;word-break:break-all">' + UI.esc(it.source) + "</div></td>" +
                "<td>" + (it.visibility === "private" ? UI.badge("私密 private", "warn") : UI.badge("公开 public", "ok")) +
                '<div class="chip-list" style="margin-top:4px">' + (it.channels || []).map((c) => '<span class="chip">' + UI.esc(c) + "</span>").join("") + "</div></td>" +
                '<td class="cell-text">' + UI.esc(it.usage || it.summary || "—") + "</td>" +
                '<td><div class="cell-actions">' +
                '<button class="btn btn-sm" type="button" data-kn-view="' + UI.esc(it.id) + '">详情</button>' +
                '<button class="btn btn-sm btn-soft" type="button" data-kn-edit="' + UI.esc(it.id) + '">编辑</button>' +
                "</div></td></tr>"
            )
            .join("") +
          "</tbody></table></div>" +
          renderPagination(data.total || 0, offset, pageSize, "kn") +
          UI.renderDiagnostics(data);

        body.querySelectorAll("[data-kn-view]").forEach((btn) => {
          btn.addEventListener("click", () => {
            const rec = items.find((x) => x.id === btn.dataset.knView);
            if (rec) openKnowledgeDetail(rec);
          });
        });
        body.querySelectorAll("[data-kn-edit]").forEach((btn) => {
          btn.addEventListener("click", () => {
            const rec = items.find((x) => x.id === btn.dataset.knEdit);
            if (rec) openKnowledgeEditor(rec);
          });
        });
        bindPagination(body, "kn", offset, pageSize, data.total || 0, (next) => {
          offset = next;
          load();
        });
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    function openKnowledgeDetail(rec) {
      UI.openModal(
        "梗库详情 · " + rec.title,
        '<div class="kv-grid">' +
          '<div class="kv-item"><div class="kv-key">条目 ID</div><div class="kv-val mono">' + UI.esc(rec.id) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">所在文件</div><div class="kv-val mono">' + UI.esc(rec.file) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">优先级 / 可见范围</div><div class="kv-val">' + UI.esc(rec.priority) + " / " + UI.esc(rec.visibility) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">来源</div><div class="kv-val mono">' + UI.esc(rec.source) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">别名 / 触发词</div><div class="kv-val">' + UI.esc((rec.keywords || []).join("、") || "无") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">适用通道</div><div class="kv-val">' + UI.esc((rec.channels || []).join(", ")) + "</div></div>" +
          "</div>" +
          (rec.summary ? '<h4 style="margin:12px 0 4px">资料说明（summary）</h4><div class="quote-box">' + UI.esc(rec.summary) + "</div>" : "") +
          (rec.usage ? '<h4 style="margin:12px 0 4px">接法（usage）</h4><div class="quote-box">' + UI.esc(rec.usage) + "</div>" : "") +
          UI.renderDiagnostics(rec, "展开条目原始 JSON"),
        '<button class="btn btn-primary" type="button" id="kn-detail-edit">编辑此条目</button>' +
          '<button class="btn" type="button" data-close-modal>关闭</button>',
        (_, foot) => {
          foot.querySelector("#kn-detail-edit").addEventListener("click", () => openKnowledgeEditor(rec));
        }
      );
    }

    function openKnowledgeEditor(existing) {
      const isEdit = !!existing;
      const rec = existing || {
        id: "meme-op-" + Date.now(),
        file: "memes.md",
        title: "",
        keywords: [],
        tags: [],
        channels: ["live", "comment", "dm", "qq_private", "qq_group"],
        priority: 50,
        visibility: "public",
        source: "operator:web",
        summary: "",
        usage: "",
      };
      const allChannels = ["live", "comment", "dm", "qq_private", "qq_group"];
      const chHTML = allChannels
        .map(
          (ch) =>
            '<label class="checkbox-label"><input type="checkbox" name="kn-ed-ch" value="' + ch + '"' +
            ((rec.channels || []).includes(ch) ? " checked" : "") + "> " + ch + "</label>"
        )
        .join(" ");

      UI.openModal(
        isEdit ? "编辑梗库条目 · " + rec.id : "新增梗库条目（fish-knowledge/v1）",
        '<div id="kn-ed-err"></div>' +
          '<div class="grid-2">' +
          '<div class="field"><label for="kn-ed-id">条目 ID</label><input id="kn-ed-id" class="input mono" value="' + UI.esc(rec.id) + '"' + (isEdit ? " disabled" : "") + "></div>" +
          '<div class="field"><label for="kn-ed-file">目标文件</label><select id="kn-ed-file" class="select"' + (isEdit ? " disabled" : "") + ">" +
          knownFiles.map((f) => '<option value="' + UI.esc(f) + '"' + (rec.file === f ? " selected" : "") + ">" + UI.esc(f) + "</option>").join("") +
          "</select></div>" +
          '<div class="field"><label for="kn-ed-title">标题（必填）</label><input id="kn-ed-title" class="input" value="' + UI.esc(rec.title) + '" placeholder="梗或词条名称"></div>' +
          '<div class="field"><label for="kn-ed-priority">优先级（0–100）</label><input id="kn-ed-priority" class="input num" type="number" min="0" max="100" value="' + UI.esc(rec.priority) + '"></div>' +
          '<div class="field"><label for="kn-ed-keywords">别名 / 触发关键词（逗号分隔）</label><input id="kn-ed-keywords" class="input" value="' + UI.esc((rec.keywords || []).join(", ")) + '" placeholder="别名1, 别名2"></div>' +
          '<div class="field"><label for="kn-ed-tags">标签（逗号分隔）</label><input id="kn-ed-tags" class="input" value="' + UI.esc((rec.tags || []).join(", ")) + '" placeholder="直播, 经典梗"></div>' +
          '<div class="field"><label for="kn-ed-vis">可见范围</label><select id="kn-ed-vis" class="select"><option value="public"' + (rec.visibility === "public" ? " selected" : "") + '>public 公开</option><option value="private"' + (rec.visibility === "private" ? " selected" : "") + ">private 私密</option></select></div>" +
          '<div class="field"><label for="kn-ed-source">来源标识（必填）</label><input id="kn-ed-source" class="input mono" value="' + UI.esc(rec.source) + '"></div>' +
          "</div>" +
          '<div class="field" style="margin-top:10px"><label>适用通道（至少选 1 个）</label><div class="row">' + chHTML + "</div></div>" +
          '<div class="field" style="margin-top:10px"><label for="kn-ed-usage">接法（memes 文件必填）</label><textarea id="kn-ed-usage" class="textarea" placeholder="什么场合怎么接这个梗">' + UI.esc(rec.usage || "") + "</textarea></div>" +
          '<div class="field" style="margin-top:10px"><label for="kn-ed-summary">资料说明（非 memes 文件必填）</label><textarea id="kn-ed-summary" class="textarea" placeholder="背景设定、资料事实">' + UI.esc(rec.summary || "") + "</textarea></div>",
        '<button class="btn" type="button" data-close-modal>取消</button>' +
          '<button class="btn btn-primary" type="button" id="kn-ed-save">校验并保存</button>',
        (body, foot) => {
          const saveBtn = foot.querySelector("#kn-ed-save");
          saveBtn.addEventListener("click", async () => {
            const errBox = body.querySelector("#kn-ed-err");
            errBox.innerHTML = "";
            const channels = Array.from(body.querySelectorAll('input[name="kn-ed-ch"]:checked')).map((el) => el.value);
            const splitList = (raw) => raw.split(/[,，\n]/).map((s) => s.trim()).filter(Boolean);
            const payload = {
              id: body.querySelector("#kn-ed-id").value.trim(),
              file: body.querySelector("#kn-ed-file").value,
              title: body.querySelector("#kn-ed-title").value.trim(),
              priority: Number(body.querySelector("#kn-ed-priority").value || 50),
              keywords: splitList(body.querySelector("#kn-ed-keywords").value),
              tags: splitList(body.querySelector("#kn-ed-tags").value),
              visibility: body.querySelector("#kn-ed-vis").value,
              source: body.querySelector("#kn-ed-source").value.trim(),
              channels,
              usage: body.querySelector("#kn-ed-usage").value.trim(),
              summary: body.querySelector("#kn-ed-summary").value.trim(),
            };
            if (!payload.id || !payload.title || channels.length === 0) {
              errBox.innerHTML = '<div class="alert alert-danger">请填写条目 ID、标题，并至少选择一个适用通道。</div>';
              return;
            }
            saveBtn.disabled = true;
            try {
              const res = await UI.api(
                isEdit ? "/api/knowledge/" + encodeURIComponent(payload.id) : "/api/knowledge",
                { method: isEdit ? "PUT" : "POST", body: payload }
              );
              UI.closeModal();
              UI.toast(res.effect_message || "已保存", res.effect_status === "effective_now" ? "ok" : "warn");
              const banner = root.querySelector("#kn-status-banner");
              if (banner && res.effect_message) {
                banner.innerHTML = '<div class="alert ' + (res.effect_status === "effective_now" ? "alert-ok" : "alert-warn") + '"><strong>保存结果：</strong>' + UI.esc(res.effect_message) + "</div>";
              }
              await load();
            } catch (err) {
              errBox.innerHTML = '<div class="alert alert-danger">' + UI.esc(err.message) + "</div>";
              saveBtn.disabled = false;
            }
          });
        }
      );
    }

    root.querySelector("#kn-search-btn").addEventListener("click", () => { offset = 0; load(); });
    root.querySelector("#kn-q").addEventListener("keydown", (e) => { if (e.key === "Enter") { offset = 0; load(); } });
    root.querySelector("#kn-add-btn").addEventListener("click", () => openKnowledgeEditor(null));
    root.querySelector("#kn-reload-btn").addEventListener("click", async () => {
      try {
        const res = await UI.api("/api/knowledge/reload", { method: "POST" });
        UI.toast(res.effect_message || "已重新加载", res.live_reload ? "ok" : "warn");
        await load();
      } catch (err) {
        UI.toast("重新加载失败：" + err.message, "danger");
      }
    });
    UI.setupShell(load);
    load();
  };

  // ==================== 10. 自我状态 ====================
  Pages.self = function mountSelf(root) {
    root.innerHTML = '<div id="sf-body"></div>';

    async function load() {
      const body = root.querySelector("#sf-body");
      UI.renderLoading(body, "正在读取自我状态与在场账本…");
      try {
        const data = await UI.api("/api/self");
        const st = data.state || {};
        const pr = data.presence || {};
        const nar = data.latest_narrative;
        const hist = data.presence_history || [];
        const dims = [
          ["能量", st.energy, "实际发言消耗的精力", st.energy < 0.30],
          ["心情", st.mood, "互动后的情绪倾向"],
          ["唤醒度", st.arousal, "对眼前动静的警觉程度"],
          ["社交电量", st.social_battery, "交谈和发言消耗的余量", st.social_battery < 0.33],
          ["投入度", st.engagement, "对当前互动的专注程度"],
          ["压力", st.stress, "连续被点名的负荷", st.stress >= 0.65],
          ["无聊度", st.boredom, "有新动静或有人互动时下降"],
        ];
        body.innerHTML =
          '<div class="grid-2">' +
          '<div class="card"><div class="card-header"><div><h2 class="card-title">七维内在状态</h2><p class="card-desc">' +
          (st.version ? "最近状态事件 " + UI.fmtTime(st.updated_at) : "当前使用初始状态") +
          ' · 安静时逐渐恢复</p></div></div>' +
          (data.proactive_rest_reason
            ? '<div class="alert alert-warn">暂缓主动接话 · ' + UI.esc(data.proactive_rest_reason) + '。点名照常回复。</div>' : "") +
          (data.reply_guidance ? '<p class="card-desc">' + UI.esc(data.reply_guidance) + "</p>" : "") +
          dims
            .map(([label, val, description, isWarn]) => {
              const pct = Math.max(0, Math.min(100, Math.round(Number(val || 0) * 100)));
              return (
                '<div class="meter-row"><div class="meter-head"><span title="' + UI.esc(description) + '">' + UI.esc(label) + '</span><span class="mono">' + pct + "% (" + Number(val || 0).toFixed(2) + ")</span></div>" +
                '<div class="meter-track"><div class="meter-fill' + (isWarn ? " warn" : "") + '" style="width:' + pct + '%"></div></div></div>'
              );
            })
            .join("") +
          "</div>" +
          '<div class="stack">' +
          '<div class="card" style="margin-bottom:0"><div class="card-header"><div><h2 class="card-title">当前在场状态</h2></div>' +
          (pr.online ? UI.badge("在线", "ok") : UI.badge("离线", "neutral")) +
          '</div><div class="kv-grid">' +
          '<div class="kv-item"><div class="kv-key">区间 ID</div><div class="kv-val mono">' + UI.esc(pr.id || "—") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">运行模式</div><div class="kv-val">' + UI.esc(data.mode) + (data.paused ? "（已暂停）" : "") + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">开始时间</div><div class="kv-val mono">' + UI.fmtTime(pr.started_at) + "</div></div>" +
          '<div class="kv-item"><div class="kv-key">最近心跳</div><div class="kv-val mono">' + UI.fmtTime(pr.last_seen_at) + "</div></div>" +
          "</div></div>" +
          '<div class="card" style="margin-bottom:0"><h2 class="card-title">最新共享自述</h2>' +
          (nar ? '<div class="quote-box">' + UI.esc(nar.text) + '</div><div class="muted mono">周期 ' + UI.esc(nar.period_kind) + " · 生成于 " + UI.fmtTime(nar.created_at) + "</div>" : '<div class="muted" style="margin-top:8px">暂无已生成的共享自述。</div>') +
          "</div></div></div>" +
          '<div class="card"><div class="card-header"><div><h2 class="card-title">近期在场与离线缺口区间</h2><p class="card-desc">可直接跳转「主人控制」为离线缺口注入内部与公开说明。</p></div></div>' +
          (hist.length === 0
            ? UI.renderEmpty("暂无在场区间历史", "")
            : '<div class="table-wrap"><table class="data-table"><thead><tr><th>ID</th><th>状态</th><th>起止时间</th><th>原因 / 公开说明</th><th>操作</th></tr></thead><tbody>' +
              hist
                .map(
                  (p) =>
                    '<tr><td class="mono">' + UI.esc(p.id) + "</td><td>" + (p.online ? UI.badge("在线", "ok") : UI.badge("离线缺口", "warn")) + '</td><td class="mono">' +
                    UI.fmtTime(p.started_at) + " → " + (p.ended_at ? UI.fmtTime(p.ended_at) : "进行中") + "</td><td>" +
                    UI.esc(p.public_text || p.reason_text || p.reason_code || "—") + "</td><td>" +
                    (!p.online ? '<a class="btn btn-sm btn-soft" href="/operator?interval_id=' + encodeURIComponent(p.id) + '">补充离线原因</a>' : '<span class="muted">—</span>') +
                    "</td></tr>"
                )
                .join("") +
              "</tbody></table></div>") +
          "</div>" +
          UI.renderDiagnostics(data);
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    UI.setupShell(load);
    load();
  };

  // ==================== 11. 审计日志 ====================
  Pages.logs = function mountLogs(root) {
    root.innerHTML =
      '<div class="filter-bar">' +
      '<div class="field"><label for="lg-actor">操作者</label><input id="lg-actor" class="input" placeholder="如 operator / system"></div>' +
      '<div class="field"><label for="lg-action">动作类型</label><input id="lg-action" class="input mono" placeholder="如 pause / memory_archive"></div>' +
      '<div class="field grow"><label for="lg-q">关键词</label><input id="lg-q" class="input" placeholder="搜索对象、决定或详情"></div>' +
      '<button class="btn btn-primary" type="button" id="lg-btn">筛选</button>' +
      "</div><div id='lg-body'></div>";

    const actionNames = {
      pause: "暂停自动回复",
      resume: "恢复自动回复",
      set_mode: "切换降级模式",
      approve_action: "批准回复动作",
      reject_action: "拒绝回复动作",
      growth_approved: "批准成长候选",
      growth_rejected: "拒绝成长候选",
      memory_archive: "归档长期记忆",
      knowledge_created: "新增梗库条目",
      knowledge_updated: "编辑梗库条目",
      temporary_injection_created: "创建临时注入",
      temporary_injection_updated: "更新临时注入",
      temporary_injection_revoked: "撤回临时注入",
      inject_presence_reason: "注入离线缺口原因",
      watch_start: "启动看直播",
      watch_stop: "停止看直播",
      watch_modality: "调整看播视觉或语音",
      fishd_shutdown: "一键关闭 fishd",
      ask: "主人提问",
    };

    async function load() {
      const body = root.querySelector("#lg-body");
      UI.renderLoading(body, "正在加载审计日志…");
      const params = new URLSearchParams({ limit: "100" });
      [["actor", "#lg-actor"], ["action", "#lg-action"], ["q", "#lg-q"]].forEach(([k, sel]) => {
        const v = root.querySelector(sel).value.trim();
        if (v) params.set(k, v);
      });
      try {
        const data = await UI.api("/api/logs?" + params.toString());
        const list = data.audit || [];
        if (list.length === 0) {
          body.innerHTML = UI.renderEmpty("暂无审计记录", "所有暂停、审批、记忆归档、梗库变更和临时注入都会记录在此。") + UI.renderDiagnostics(data);
          return;
        }
        body.innerHTML =
          '<div class="table-wrap"><table class="data-table"><thead><tr><th>时间</th><th>操作者</th><th>动作</th><th>对象</th><th>结果 / 详情</th></tr></thead><tbody>' +
          list
            .map(
              (a) =>
                '<tr><td class="mono">' + UI.fmtTime(a.at) + "</td><td>" + UI.badge(a.actor || "system", "neutral") + "</td><td><strong>" +
                UI.esc(actionNames[a.action] || a.action) + '</strong><div class="mono muted">' + UI.esc(a.action) + '</div></td><td class="mono">' +
                UI.esc(a.subject) + "</td><td>" + UI.esc(a.decision) + (a.detail ? '<div class="muted">' + UI.esc(a.detail) + "</div>" : "") + "</td></tr>"
            )
            .join("") +
          "</tbody></table></div>" +
          UI.renderDiagnostics(data);
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    root.querySelector("#lg-btn").addEventListener("click", load);
    UI.setupShell(load);
    load();
  };

  // ==================== 12. 账号与通道 ====================
  Pages.accounts = function mountAccounts(root) {
    root.innerHTML = '<div id="ac-body"></div><section class="card"><h3>插件控制（仅本次运行）</h3>' +
      '<input id="plugin-id" placeholder="插件 ID"><button class="btn" data-plugin="enable">启用</button>' +
      '<button class="btn" data-plugin="disable">停用</button><button class="btn" data-plugin="reload">重载</button>' +
      '<button class="btn" data-plugin="">刷新</button><p id="plugin-state"></p></section>';
    async function plugins(op) {
      const state = root.querySelector("#plugin-state");
      const id = root.querySelector("#plugin-id").value.trim();
      if (op && !/^[a-z][a-z0-9_-]{0,63}$/.test(id)) {
        state.textContent = "请输入有效的插件 ID";
        return;
      }
      try {
        const data = await UI.api("/api/plugins" + (op ? "/" + id + "/" + op : ""), op ? { method: "POST" } : {});
        const link = data.link;
        state.textContent = "第 " + data.generation + " 代，已启用 " + data.active.join("、") +
          (link ? "。最近链接 #" + link.seq + " " + link.stage + " " + link.elapsed_ms + " ms" : "");
      } catch {
        state.textContent = "插件控制不可用，请检查主人鉴权、插件开关和 ID。";
      }
    }
    root.querySelectorAll("[data-plugin]").forEach((button) => {
      button.onclick = () => plugins(button.dataset.plugin);
    });
    plugins("");

    const channelBadge = (st) => {
      if (st === "active") return UI.badge("通道已连接", "ok");
      if (st === "starting") return UI.badge("正在连接", "info");
      if (st === "degraded") return UI.badge("通道降级/异常", "danger");
      if (st === "stopped") return UI.badge("已关闭采集", "neutral");
      if (st === "unconfigured") return UI.badge("未配置", "warn");
      if (st === "offline") return UI.badge("通道离线", "neutral");
      return UI.badge(st || "未知", "neutral");
    };

    const loginBadge = (st) => {
      if (st === "authenticated") return UI.badge("凭据有效（已连通）", "ok");
      if (st === "configured_unverified") return UI.badge("已配置（待连通验证）", "info");
      if (st === "auth_error") return UI.badge("登录/凭据失效", "danger");
      if (st === "missing") return UI.badge("未配置凭据", "warn");
      return UI.badge("登录状态未知", "neutral");
    };

    const runModeLabel = (mode) => {
      if (mode === "off") return "关闭";
      if (mode === "collect_only") return "仅采集";
      if (mode === "auto_reply") return "自动回复";
      return mode || "未知";
    };

    const runModeBadge = (mode, configured) => {
      if (!configured) return UI.badge("未配置（锁定关闭）", "warn");
      if (mode === "off") return UI.badge("运行开关：关闭", "danger");
      if (mode === "collect_only") return UI.badge("运行开关：仅采集", "warn");
      if (mode === "auto_reply") return UI.badge("运行开关：自动回复", "ok");
      return UI.badge("运行开关：" + (mode || "未知"), "neutral");
    };

    const runModeHint = (mode, globalPaused) => {
      if (mode === "off") return "已停止该通道采集与新投递；切换前已排队动作会在实际发送前被拦截，重新开启也不补发关闭期间积压。";
      if (mode === "collect_only") return "保留入站消息采集与历史记录，禁止自动生成和发送回复；切换回自动回复时只处理新消息。";
      if (mode === "auto_reply") {
        if (globalPaused) return "当前通道设为自动回复，但全局回复已暂停（全局暂停优先，当前不会自动回复）。";
        return "正常采集并允许自动回复（仍受全局暂停、私信基线窗口与审批策略约束）。";
      }
      return "";
    };

    const isManagedChannel = (ch) => ch === "live" || ch === "dm" || ch === "comment" || ch === "qq";

    const renderModeSwitch = (a, globalPaused, controlEnabled) => {
      const ch = a.channel || a.id;
      if (!isManagedChannel(ch)) {
        return "";
      }
      const mode = a.run_mode || "off";
      const canSwitch = !!(controlEnabled && a.configured && a.can_control);
      const lockReason = a.mode_locked_reason || a.unconfigured_reason || "";
      const modes = [
        { key: "off", label: "关闭" },
        { key: "collect_only", label: "仅采集" },
        { key: "auto_reply", label: "自动回复" },
      ];
      const buttons = modes
        .map((m) => {
          const active = mode === m.key;
          return (
            '<button class="mode-switch-btn' +
            (active ? " is-active" : "") +
            '" type="button" data-channel="' +
            UI.esc(ch) +
            '" data-mode="' +
            UI.esc(m.key) +
            '" aria-pressed="' +
            (active ? "true" : "false") +
            '"' +
            (canSwitch ? "" : " disabled") +
            (lockReason ? ' title="' + UI.esc(lockReason) + '"' : "") +
            ">" +
            UI.esc(m.label) +
            "</button>"
          );
        })
        .join("");

      return (
        '<div class="mode-switch-box">' +
        '<div class="mode-switch-head">' +
        "<div><strong>独立运行开关</strong> " +
        runModeBadge(mode, a.configured) +
        "</div>" +
        '<div class="mode-switch" role="group" aria-label="' +
        UI.esc((a.display_name || ch) + " 运行开关") +
        '">' +
        buttons +
        "</div></div>" +
        (lockReason
          ? '<div class="alert alert-warn" style="margin:8px 0 0">不可切换原因：' + UI.esc(lockReason) + "</div>"
          : '<div class="mode-switch-note">' +
            UI.esc(runModeHint(mode, globalPaused)) +
            (a.auto_reply_since ? " · 自动回复生效起点：" + UI.fmtTime(a.auto_reply_since) : "") +
            (a.mode_updated_at ? " · 最近切换：" + UI.fmtTime(a.mode_updated_at) : "") +
            "</div>") +
        "</div>"
      );
    };

    async function switchMode(channelName, targetMode, btn) {
      const box = btn.closest(".mode-switch");
      const allBtns = box ? Array.from(box.querySelectorAll("button")) : [btn];
      allBtns.forEach((b) => {
        b.disabled = true;
      });
      try {
        await UI.api("/api/accounts/" + encodeURIComponent(channelName) + "/mode", {
          method: "POST",
          body: { mode: targetMode, reason: "账号与通道页切换" },
        });
        UI.toast("通道 " + channelName + " 已切换为「" + runModeLabel(targetMode) + "」（即时生效并已记录审计）", "ok");
        await load();
      } catch (err) {
        UI.toast("切换失败：" + (err.message || err), "danger");
        await load();
      }
    }

    async function load() {
      const body = root.querySelector("#ac-body");
      UI.renderLoading(body, "正在检查通道与账号健康…");
      try {
        const data = await UI.api("/api/accounts");
        const list = data.accounts || [];
        const globalPaused = !!data.global_paused;
        const globalMode = data.global_mode || "";
        const controlEnabled = data.channel_control_enabled !== false;
        const capNote =
          (list[0] && list[0].capabilities && list[0].capabilities.note) ||
          (data.capabilities && data.capabilities.note) ||
          "扫码登录、凭据续期与多账号切换尚未接通，当前请在环境变量或凭据文件中更新后重启。";

        body.innerHTML =
          (globalPaused
            ? '<div class="alert alert-warn"><div><strong>全局回复已暂停（优先于各通道开关）</strong><div style="margin-top:4px">当前全局模式为 <span class="mono">' +
              UI.esc(globalMode || "paused") +
              '</span>，所有通道的自动回复均已暂停。如需恢复，请前往<a href="/operator">主人控制</a>恢复全局回复。</div></div></div>'
            : "") +
          '<div class="alert alert-info"><div><strong>安全与能力边界说明</strong><div style="margin-top:4px">' +
          UI.esc(capNote) +
          "<br>直播、私信、评论和 QQ 通道独立开关（关闭 / 仅采集 / 自动回复）即时生效、重启保留并写入审计；房间专用入口继续禁止启用私信。凭据原文（Cookie / Token）不会进入任何页面、接口响应或日志。</div></div>" +
          '<div class="row">' +
          '<button class="btn btn-sm" type="button" disabled title="尚未接通">扫码登录（未接通）</button>' +
          '<button class="btn btn-sm" type="button" disabled title="尚未接通">凭据续期（未接通）</button>' +
          '<button class="btn btn-sm" type="button" disabled title="尚未接通">切换账号（未接通）</button>' +
          "</div></div>" +
          (list.length === 0
            ? UI.renderEmpty("当前未启用外部平台通道", "可能处于本地演示/影子测试模式，或尚未在配置中开启 live/comment/dm/qq 通道。")
            : '<div class="grid-2">' +
              list
                .map(
                  (a) =>
                    '<div class="card" data-account-channel="' + UI.esc(a.channel || a.id) + '">' +
                    '<div class="card-header"><div><h3 class="card-title">' + UI.esc(a.display_name || a.id) + '</h3><div class="muted mono">平台 ' + UI.esc(a.platform) + " · 通道 " + UI.esc(a.id) + (a.room_id ? " · 房间 " + UI.esc(a.room_id) : "") + "</div></div></div>" +
                    '<div class="row" style="margin-bottom:10px">' +
                    "<span>通道状态：</span>" + channelBadge(a.channel_status || a.status) +
                    '<span style="margin-left:8px">账号登录：</span>' + loginBadge(a.login_status) +
                    "</div>" +
                    renderModeSwitch(a, globalPaused, controlEnabled) +
                    '<div class="kv-grid">' +
                    '<div class="kv-item"><div class="kv-key">凭据来源（脱敏）</div><div class="kv-val">' + UI.esc(a.credential_source || "未提供") + "</div></div>" +
                    '<div class="kv-item"><div class="kv-key">最近检查时间</div><div class="kv-val mono">' + UI.fmtTime(a.last_checked_at) + "</div></div>" +
                    '<div class="kv-item"><div class="kv-key">最近事件时间</div><div class="kv-val mono">' + UI.fmtTime(a.last_event_at) + "</div></div>" +
                    '<div class="kv-item"><div class="kv-key">重连次数</div><div class="kv-val num">' + UI.fmtNum(a.reconnects || 0) + "</div></div>" +
                    "</div>" +
                    (a.health_note ? '<div class="alert alert-danger" style="margin-top:10px;margin-bottom:0">失败说明：' + UI.esc(a.health_note) + "</div>" : "") +
                    "</div>"
                )
                .join("") +
              "</div>") +
          UI.renderDiagnostics(data);

        body.querySelectorAll(".mode-switch-btn[data-channel]").forEach((btn) => {
          btn.addEventListener("click", () => {
            const ch = btn.getAttribute("data-channel");
            const mode = btn.getAttribute("data-mode");
            if (!ch || !mode || btn.disabled) return;
            if (btn.classList.contains("is-active")) return;
            switchMode(ch, mode, btn);
          });
        });
      } catch (err) {
        UI.renderErrorCard(body, err, load);
      }
    }

    UI.setupShell(load);
    load();
  };

  // ==================== 13. 主人控制与临时注入 ====================
  Pages.operator = function mountOperator(root) {
    const qsp = UI.qs();
    const preThread = qsp.get("thread_id") || "";
    const preInterval = qsp.get("interval_id") || "";

    root.innerHTML =
      '<div id="op-shutdown-banner"></div>' +
      '<div class="card">' +
      '<div class="card-header"><div><h2 class="card-title">1. 回复开关、看直播控制与进程关停</h2><p class="card-desc">直接控制自动回复闸门、后台看直播循环、降级模式以及优雅关闭 fishd，改动立即生效并写入审计。</p></div><div id="op-status-badges"></div></div>' +
      '<div class="row">' +
      '<button class="btn btn-warn" type="button" id="op-pause-btn">暂停回复</button>' +
      '<button class="btn btn-primary" type="button" id="op-resume-btn">恢复回复</button>' +
      '<button class="btn btn-soft" type="button" id="op-watch-start-btn">启动看直播</button>' +
      '<button class="btn btn-warn" type="button" id="op-watch-stop-btn">停止看直播</button>' +
      '<button class="btn btn-soft" type="button" id="op-proactive-enable-btn">开启直播主动接话</button>' +
      '<button class="btn" type="button" id="op-proactive-disable-btn">关闭直播主动接话</button>' +
      '<select id="op-mode-sel" class="select" style="width:200px"><option value="normal">normal（正常）</option><option value="busy">busy（繁忙）</option><option value="text_only">text_only（仅文本）</option><option value="read_only">read_only（只读不回复）</option><option value="offline">offline（离线）</option></select>' +
      '<button class="btn" type="button" id="op-mode-btn">应用模式</button>' +
      '<button class="btn btn-danger" type="button" id="op-shutdown-btn">一键关闭 fishd</button>' +
      '</div><div class="kv-grid" style="margin-top:10px"><div class="kv-item" data-watch-modality="vision">视觉</div>' +
      '<div class="kv-item" data-watch-modality="asr">语音识别（ASR）</div></div>' +
      '<div id="op-watch-note" class="muted" style="margin-top:8px"></div><div id="op-proactive-note" class="muted" style="margin-top:4px"></div></div>' +

      '<div class="card">' +
      '<div class="card-header"><div><h2 class="card-title">2. 临时注入（语气 / 指令 / 情境）</h2><p class="card-desc">仅在指定场景和时间生效。结束后可在该场景回查当时的版本。</p></div></div>' +
      '<div class="grid-2">' +
      '<div class="stack">' +
      '<div class="field"><label for="inj-thread-sel">选择已有场景</label><select id="inj-thread-sel" class="select"><option value="">正在加载场景列表…</option></select></div>' +
      '<div class="field"><label for="inj-thread">适用房间或会话 Thread ID（必填，禁止通配）</label><input id="inj-thread" class="input mono" value="' + UI.esc(preThread) + '" placeholder="例如 live:100001 或 dm:12345"></div>' +
      '<div class="grid-2">' +
      '<div class="field"><label for="inj-kind">注入类别</label><select id="inj-kind" class="select"><option value="tone">临时语气 (tone)</option><option value="instruction">临时指令 (instruction)</option><option value="situation">临时情境 (situation)</option></select></div>' +
      '<div class="field"><label for="inj-ttl">有效期</label><select id="inj-ttl" class="select"><option value="15">15 分钟</option><option value="30" selected>30 分钟</option><option value="60">1 小时</option><option value="180">3 小时</option><option value="720">12 小时</option><option value="custom">自定义截止时间</option></select></div>' +
      "</div>" +
      '<div class="field" id="inj-custom-exp-wrap" hidden><label for="inj-custom-exp">自定义截止时间（本地时间）</label><input id="inj-custom-exp" class="input" type="datetime-local"></div>' +
      '<div class="field"><label for="inj-content">注入内容（≤500 字）</label><textarea id="inj-content" class="textarea" maxlength="500" placeholder="例如：今天先别提抽卡，说话稍微温柔一点；或在玩恐怖游戏时别剧透。"></textarea></div>' +
      '<div class="row"><button class="btn btn-primary" type="button" id="inj-submit-btn">发布临时注入</button><span id="inj-form-msg" class="muted"></span></div>' +
      "</div>" +
      '<div><div class="row-between" style="margin-bottom:8px"><strong>当前与历史临时注入</strong>' +
      '<select id="inj-filter-status" class="select" style="width:140px"><option value="">全部状态</option><option value="active">仅生效中</option><option value="expired">已过期</option><option value="revoked">已撤回</option></select></div>' +
      '<div id="inj-list"></div><button class="btn btn-sm" type="button" id="inj-history-btn">查看所选场景的注入历史</button><div id="inj-history"></div></div>' +
      "</div></div>" +

      '<div class="grid-2">' +
      '<div class="card"><h2 class="card-title">3. 向鱼提问（基于账本核实）</h2><p class="card-desc">涉及在线、直播、说过/做过时查账本，不编造。</p>' +
      '<div class="row" style="margin:10px 0"><input id="op-ask-input" class="input" style="flex:1" placeholder="例如：你现在在线吗？刚才直播说过什么？"><button class="btn btn-primary" type="button" id="op-ask-btn">提问</button></div>' +
      '<div id="op-msg-list"></div></div>' +

      '<div class="card"><h2 class="card-title">4. 离线缺口原因注入</h2><p class="card-desc">为检测到的离线区间分别记录内部原因与可公开说法。</p>' +
      '<div class="stack" style="margin-top:10px">' +
      '<div class="field"><label for="op-gap-sel">选择离线区间（或手动输入 ID）</label><select id="op-gap-sel" class="select"><option value="">加载中…</option></select></div>' +
      '<div class="field"><label for="op-gap-id">区间 ID</label><input id="op-gap-id" class="input mono" type="number" value="' + UI.esc(preInterval) + '" placeholder="输入数字 interval_id"></div>' +
      '<div class="field"><label for="op-gap-internal">内部事实（仅主人与系统可见）</label><input id="op-gap-internal" class="input" placeholder="例如：服务器升级停机维护"></div>' +
      '<div class="field"><label for="op-gap-public">公开解释（鱼对外可说的理由）</label><input id="op-gap-public" class="input" placeholder="例如：刚才睡了一觉刚醒"></div>' +
      '<button class="btn btn-primary" type="button" id="op-gap-btn">保存离线解释</button>' +
      "</div></div></div>" +
      '<div id="op-diag-slot"></div>';

    let loadVersion = 0;
    const renderWatchModalities = UI.bindWatchModalities(root, loadAll);
    const historyButton = root.querySelector("#inj-history-btn");
    historyButton.addEventListener("click", async () => {
      const thread = root.querySelector("#inj-thread").value.trim();
      const slot = root.querySelector("#inj-history");
      if (!thread) {
        UI.toast("请先选择或填写场景", "warn");
        return;
      }
      historyButton.disabled = true;
      slot.textContent = "正在读取注入历史…";
      try {
        const data = await UI.api("/api/operator/injections/history?thread_id=" + encodeURIComponent(thread));
        const rows = data.history || [];
        slot.innerHTML = rows.length === 0
          ? UI.renderEmpty("这个场景暂无已结束的版本")
          : '<div class="stack"><strong class="mono">' + UI.esc(thread) + "</strong>" + rows.map((item) =>
              '<div class="kv-item"><div class="muted">' + UI.esc(UI.injectionKindLabel(item.kind)) + " · " +
              UI.fmtTime(item.started_at) + " → " + UI.fmtTime(item.ended_at) + " · " +
              UI.esc(({ edited: "已被替换", revoked: "已撤回", expired: "已到期" })[item.end_reason] || "已结束") +
              '</div><div class="quote-box">' + UI.esc(item.content) + "</div></div>"
            ).join("") + "</div>";
      } catch (err) {
        UI.renderErrorCard(slot, err, () => historyButton.click());
      } finally {
        historyButton.disabled = false;
      }
    });
    async function loadAll() {
      const version = ++loadVersion;
      const [statusRes, scenesRes, injRes, msgsRes, selfRes] = await Promise.allSettled([
        UI.api("/api/status"),
        UI.api("/api/scenes?limit=50"),
        UI.api("/api/operator/injections?status=" + encodeURIComponent(root.querySelector("#inj-filter-status").value)),
        UI.api("/api/operator/messages?limit=20"),
        UI.api("/api/self"),
      ]);

      if (version !== loadVersion) return;
      if (statusRes.status === "rejected") {
        UI.renderErrorCard(root.querySelector("#inj-list"), statusRes.reason, loadAll);
        return;
      }
      const st = statusRes.value;
      renderWatchModalities(st);
      UI.updateGlobalChrome(st);
      const watch = st.watch || {};
      const watchRunning = !!watch.running;
      const proactiveOn = !!st.live_room_proactive;
      const sb = root.querySelector("#op-status-badges");
      sb.innerHTML =
        UI.badge(st.paused ? "已暂停" : "运行中", st.paused ? "warn" : "ok") + " " +
        UI.badge("模式：" + st.mode, "info") + " " +
        UI.badge(watchRunning ? "看直播运行中" : "看直播未运行", watchRunning ? "ok" : "neutral") + " " +
        UI.badge(proactiveOn ? "直播主动接话：开启" : "直播主动接话：关闭", proactiveOn ? "ok" : "neutral");
      root.querySelector("#op-mode-sel").value = st.mode || "normal";

      const proEnableBtn = root.querySelector("#op-proactive-enable-btn");
      const proDisableBtn = root.querySelector("#op-proactive-disable-btn");
      const proNote = root.querySelector("#op-proactive-note");
      const proCtrlOK = st.live_room_proactive_control_available === true;
      if (proEnableBtn && proDisableBtn) {
        proEnableBtn.disabled = !proCtrlOK || proactiveOn;
        proDisableBtn.disabled = !proCtrlOK || !proactiveOn;
      }
      if (proNote) {
        if (!proCtrlOK) proNote.textContent = "直播主动接话：当前运行模式未装配控制端口（默认关闭）。";
        else if (proactiveOn) proNote.textContent = "直播主动接话：已开启（仅在同房间新鲜画面 + 两位不同观众同题弹幕时接一句，同题只接一次；不影响点名回复与私信禁用）。";
        else proNote.textContent = "直播主动接话：已关闭（默认；普通闲聊仅留上下文，点名回复照常运行）。";
      }

      const watchStartBtn = root.querySelector("#op-watch-start-btn");
      const watchStopBtn = root.querySelector("#op-watch-stop-btn");
      const watchNote = root.querySelector("#op-watch-note");
      const watchCtrlOK = st.watch_control_available !== false;
      const canStartWatch = watch.can_start === true;
      if (watchStartBtn && watchStopBtn) {
        watchStartBtn.disabled = !watchCtrlOK || watchRunning || !canStartWatch;
        watchStopBtn.disabled = !watchCtrlOK || !watchRunning;
      }
      if (watchNote) {
        if (!watchCtrlOK) watchNote.textContent = "看播控制：当前模式未装配看播控制器。";
        else if (watchRunning) watchNote.textContent = "看播状态：正在运行（房间 " + (watch.room_id || watch.last_stream_id || "—") + "，模态 " + (watch.modalities || "—") + "）。";
        else if (!canStartWatch) watchNote.textContent = "看播状态：未配置看播源（" + (watch.last_error || watch.modalities || "watch.enabled=false") + "），无法启动。";
        else watchNote.textContent = "看播状态：已就绪但未启动（房间 " + (watch.room_id || "—") + "），点击「启动看直播」即可开始。";
      }
      const shutBtn = root.querySelector("#op-shutdown-btn");
      if (shutBtn) shutBtn.disabled = st.shutdown_available === false;

      if (scenesRes.status === "fulfilled") {
        const scenes = scenesRes.value.scenes || [];
        const sel = root.querySelector("#inj-thread-sel");
        sel.innerHTML =
          '<option value="">— 从已有活跃场景选择 —</option>' +
          scenes.map((s) => '<option value="' + UI.esc(s.thread.id) + '">' + UI.esc(s.thread.id + " (" + UI.channelLabel(s.thread.channel) + ")") + "</option>").join("");
        if (preThread) sel.value = preThread;
      }

      if (injRes.status === "fulfilled") {
        renderInjections(injRes.value.injections || []);
      } else {
        UI.renderErrorCard(root.querySelector("#inj-list"), injRes.reason, loadAll);
      }

      if (msgsRes.status === "fulfilled") {
        const msgs = msgsRes.value.messages || [];
        const box = root.querySelector("#op-msg-list");
        box.innerHTML = msgs.length === 0
          ? UI.renderEmpty("暂无主人问答记录", "")
          : '<div class="stack">' +
            msgs
              .map(
                (m) =>
                  '<div class="kv-item"><div class="kv-key">' + UI.badge(m.kind, "neutral") + " · " + UI.fmtTime(m.created_at) + "</div>" +
                  (m.question ? '<div style="margin-top:4px"><strong>问：</strong>' + UI.esc(m.question) + "</div>" : "") +
                  (m.answer ? '<div style="margin-top:4px"><strong>答：</strong>' + UI.esc(m.answer) + "</div>" : "") +
                  (m.public_text ? '<div class="muted" style="margin-top:4px">公开解释：' + UI.esc(m.public_text) + "</div>" : "") +
                  "</div>"
              )
              .join("") +
            "</div>";
      }

      if (selfRes.status === "fulfilled") {
        const hist = (selfRes.value.presence_history || []).filter((p) => !p.online);
        const sel = root.querySelector("#op-gap-sel");
        sel.innerHTML =
          '<option value="">' + (hist.length ? "— 选择离线缺口区间 —" : "暂无离线缺口区间") + "</option>" +
          hist.map((p) => '<option value="' + UI.esc(p.id) + '">#' + UI.esc(p.id) + " · " + UI.fmtTime(p.started_at) + " → " + UI.fmtTime(p.ended_at) + "</option>").join("");
        if (preInterval) sel.value = preInterval;
      }

      root.querySelector("#op-diag-slot").innerHTML = UI.renderDiagnostics(
        { status: st, injections: injRes.status === "fulfilled" ? injRes.value : null },
        "展开控制面原始 JSON"
      );
    }

    function renderInjections(list) {
      const box = root.querySelector("#inj-list");
      if (list.length === 0) {
        box.innerHTML = UI.renderEmpty("暂无临时注入", "左侧填写目标场景、类别与有效期即可生效。");
        return;
      }
      box.innerHTML =
        '<div class="stack">' +
        list
          .map((inj) => {
            const stBadge =
              inj.status === "active"
                ? UI.badge("生效中", "ok")
                : inj.status === "pending"
                ? UI.badge("未生效", "neutral")
                : inj.status === "revoked"
                ? UI.badge("已撤回", "neutral")
                : UI.badge("已过期", "warn");
            return (
              '<div class="kv-item" style="background:var(--surface)">' +
              '<div class="row-between"><div class="row">' + stBadge + " " + UI.badge(UI.injectionKindLabel(inj.kind), "info") +
              ' <span class="mono">' + UI.esc(inj.thread_id) + "</span></div>" +
              '<span class="mono muted">至 ' + UI.fmtTime(inj.expires_at) + "</span></div>" +
              '<div class="quote-box" style="margin:8px 0">' + UI.esc(inj.content) + "</div>" +
              '<div class="row-between"><span class="mono muted">' + UI.esc(inj.id) + "</span>" +
              '<div class="row">' +
              (inj.status !== "revoked" ? '<button class="btn btn-sm" type="button" data-inj-edit="' + UI.esc(inj.id) + '">修改</button>' : "") +
              (inj.status === "active" ? '<button class="btn btn-sm btn-danger" type="button" data-inj-revoke="' + UI.esc(inj.id) + '">撤回</button>' : "") +
              "</div></div></div>"
            );
          })
          .join("") +
        "</div>";

      box.querySelectorAll("[data-inj-edit]").forEach((btn) => {
        btn.addEventListener("click", () => {
          const item = list.find((x) => x.id === btn.dataset.injEdit);
          if (item) openEditInjectionModal(item);
        });
      });
      box.querySelectorAll("[data-inj-revoke]").forEach((btn) => {
        btn.addEventListener("click", async () => {
          btn.disabled = true;
          try {
            await UI.api("/api/operator/injections/" + encodeURIComponent(btn.dataset.injRevoke) + "/revoke", {
              method: "POST",
              body: { reason: "主人手动撤回" },
            });
            UI.toast("已撤回临时注入，后续回复恢复原设定", "ok");
            await loadAll();
          } catch (err) {
            UI.toast("撤回失败：" + err.message, "danger");
            btn.disabled = false;
          }
        });
      });
    }

    function openEditInjectionModal(inj) {
      UI.openModal(
        "修改临时注入 · " + inj.id,
        '<div id="inj-ed-err"></div>' +
          '<div class="field"><label for="inj-ed-thread">适用场景 Thread ID</label><input id="inj-ed-thread" class="input mono" value="' + UI.esc(inj.thread_id) + '"></div>' +
          '<div class="grid-2" style="margin-top:10px">' +
          '<div class="field"><label for="inj-ed-kind">类别</label><select id="inj-ed-kind" class="select">' +
          '<option value="tone"' + (inj.kind === "tone" ? " selected" : "") + '>临时语气 (tone)</option>' +
          '<option value="instruction"' + (inj.kind === "instruction" ? " selected" : "") + '>临时指令 (instruction)</option>' +
          '<option value="situation"' + (inj.kind === "situation" ? " selected" : "") + ">临时情境 (situation)</option></select></div>" +
          '<div class="field"><label for="inj-ed-ttl">延长/重设有效期</label><select id="inj-ed-ttl" class="select"><option value="">保持原截止时间</option><option value="15">从现在起 15 分钟</option><option value="30">从现在起 30 分钟</option><option value="60">从现在起 1 小时</option><option value="180">从现在起 3 小时</option></select></div>' +
          "</div>" +
          '<div class="field" style="margin-top:10px"><label for="inj-ed-content">内容</label><textarea id="inj-ed-content" class="textarea" maxlength="500">' + UI.esc(inj.content) + "</textarea></div>",
        '<button class="btn" type="button" data-close-modal>取消</button><button class="btn btn-primary" type="button" id="inj-ed-save">保存修改</button>',
        (body, foot) => {
          foot.querySelector("#inj-ed-save").addEventListener("click", async () => {
            const payload = {
              thread_id: body.querySelector("#inj-ed-thread").value.trim(),
              kind: body.querySelector("#inj-ed-kind").value,
              content: body.querySelector("#inj-ed-content").value.trim(),
            };
            const ttl = body.querySelector("#inj-ed-ttl").value;
            if (ttl) payload.duration_minutes = Number(ttl);
            try {
              await UI.api("/api/operator/injections/" + encodeURIComponent(inj.id), { method: "PUT", body: payload });
              UI.closeModal();
              UI.toast("临时注入已更新", "ok");
              await loadAll();
            } catch (err) {
              body.querySelector("#inj-ed-err").innerHTML = '<div class="alert alert-danger">' + UI.esc(err.message) + "</div>";
            }
          });
        }
      );
    }

    root.querySelector("#inj-thread-sel").addEventListener("change", (e) => {
      if (e.target.value) root.querySelector("#inj-thread").value = e.target.value;
    });
    root.querySelector("#inj-ttl").addEventListener("change", (e) => {
      root.querySelector("#inj-custom-exp-wrap").hidden = e.target.value !== "custom";
    });
    root.querySelector("#inj-filter-status").addEventListener("change", loadAll);
    root.querySelector("#op-gap-sel").addEventListener("change", (e) => {
      if (e.target.value) root.querySelector("#op-gap-id").value = e.target.value;
    });

    root.querySelector("#op-pause-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/pause", { method: "POST", body: { reason: "operator_panel" } });
        UI.toast("已暂停回复", "ok");
        await loadAll();
      } catch (err) { UI.toast("暂停失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-resume-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/resume", { method: "POST", body: { reason: "operator_panel" } });
        UI.toast("已恢复回复", "ok");
        await loadAll();
      } catch (err) { UI.toast("恢复失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-mode-btn").addEventListener("click", async () => {
      try {
        const mode = root.querySelector("#op-mode-sel").value;
        await UI.api("/api/operator/mode", { method: "POST", body: { mode } });
        UI.toast("已切换为 " + mode, "ok");
        await loadAll();
      } catch (err) { UI.toast("切换失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-watch-start-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/watch/start", { method: "POST", body: { reason: "operator_panel" } });
        UI.toast("已启动后台看直播", "ok");
        await loadAll();
      } catch (err) { UI.toast("启动看直播失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-watch-stop-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/watch/stop", { method: "POST", body: { reason: "operator_panel" } });
        UI.toast("已停止后台看直播", "ok");
        await loadAll();
      } catch (err) { UI.toast("停止看直播失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-proactive-enable-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/live_room_proactive", { method: "POST", body: { enabled: true, reason: "operator_panel" } });
        UI.toast("已开启直播主动接话", "ok");
        await loadAll();
      } catch (err) { UI.toast("开启直播主动接话失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-proactive-disable-btn").addEventListener("click", async () => {
      try {
        await UI.api("/api/operator/live_room_proactive", { method: "POST", body: { enabled: false, reason: "operator_panel" } });
        UI.toast("已关闭直播主动接话", "ok");
        await loadAll();
      } catch (err) { UI.toast("关闭直播主动接话失败：" + err.message, "danger"); }
    });
    root.querySelector("#op-shutdown-btn").addEventListener("click", () => {
      UI.openShutdownModal((res) => {
        const banner = root.querySelector("#op-shutdown-banner");
        if (banner) {
          banner.innerHTML =
            '<div class="alert alert-warn"><strong>fishd 正在优雅关闭</strong><div>' +
            UI.esc((res && res.message) || "服务即将退出，如需重新使用请再次启动程序。") +
            "</div></div>";
        }
        root.querySelector("#op-shutdown-btn").disabled = true;
      });
    });

    root.querySelector("#inj-submit-btn").addEventListener("click", async () => {
      const msg = root.querySelector("#inj-form-msg");
      msg.textContent = "";
      const payload = {
        thread_id: root.querySelector("#inj-thread").value.trim(),
        kind: root.querySelector("#inj-kind").value,
        content: root.querySelector("#inj-content").value.trim(),
      };
      const ttl = root.querySelector("#inj-ttl").value;
      if (ttl === "custom") {
        const raw = root.querySelector("#inj-custom-exp").value;
        if (!raw) {
          msg.textContent = "请选择自定义截止时间";
          return;
        }
        payload.expires_at = new Date(raw).toISOString();
      } else {
        payload.duration_minutes = Number(ttl);
      }
      try {
        await UI.api("/api/operator/injections", { method: "POST", body: payload });
        root.querySelector("#inj-content").value = "";
        UI.toast("临时注入已生效（仅限目标场景）", "ok");
        await loadAll();
      } catch (err) {
        msg.textContent = err.message;
        UI.toast("发布失败：" + err.message, "danger");
      }
    });

    root.querySelector("#op-ask-btn").addEventListener("click", async () => {
      const input = root.querySelector("#op-ask-input");
      const q = input.value.trim();
      if (!q) return;
      try {
        await UI.api("/api/operator/ask", { method: "POST", body: { question: q } });
        input.value = "";
        UI.toast("已记录提问与账本回答", "ok");
        await loadAll();
      } catch (err) { UI.toast("提问失败：" + err.message, "danger"); }
    });

    root.querySelector("#op-gap-btn").addEventListener("click", async () => {
      const id = Number(root.querySelector("#op-gap-id").value);
      const internal = root.querySelector("#op-gap-internal").value.trim();
      const pub = root.querySelector("#op-gap-public").value.trim();
      if (!id) { UI.toast("请先选择或填写区间 ID", "warn"); return; }
      try {
        await UI.api("/api/operator/inject_presence", { method: "POST", body: { interval_id: id, internal, public: pub } });
        root.querySelector("#op-gap-internal").value = "";
        root.querySelector("#op-gap-public").value = "";
        UI.toast("离线缺口说明已保存", "ok");
        await loadAll();
      } catch (err) { UI.toast("注入失败：" + err.message, "danger"); }
    });

    UI.setupShell(loadAll);
    loadAll();
  };
})(typeof window !== "undefined" ? window : globalThis);
