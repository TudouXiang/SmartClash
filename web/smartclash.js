// Native workbench module, also embedded by the standalone WebView2 host.
const smartClashDesk = (() => {
  const solo = !!document.getElementById('smartclash-root')
  const q = (s) => root?.querySelector(s)
  const esc = (v) =>
    String(v ?? '').replace(
      /[&<>"']/g,
      (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c],
    )
  const icon = (k, w = 16) =>
    '<svg width="' +
    w +
    '" height="' +
    w +
    '" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="' +
    {
      plus: 'M12 5v14M5 12h14',
      close: 'M5 5l14 14M5 19L19 5',
      up: 'm6 14 6-6 6 6',
      down: 'm6 10 6 6 6-6',
      bolt: 'M14 2 4 14h7l-1 8 10-12h-7z',
      route: 'M4 4h6v6H4zM14 14h6v6h-6zM7 10v7h7M17 14V7h-7',
      subs: 'M5 16a3 3 0 1 1-1 1m0-7a10 10 0 0 1 10 10M4 4a16 16 0 0 1 16 16',
      sliders: 'M4 7h6m4 0h6M4 17h10m4 0h2M10 4v6h4V4zM14 14v6h4v-6z',
      trace: 'M3 4h18v16H3zM6 10l3 2-3 2m6 1h6',
      sync: 'M20 11a8 8 0 0 0-14-5l-2 3m0-5v5h5M4 13a8 8 0 0 0 14 5l2-3m0 5v-5h-5',
      edit: 'm4 16 13-13 4 4L8 20l-5 1zM14 6l4 4',
      copy: 'M8 8h12v13H8zM4 16V3h11',
      dots: 'M5 12h.1m6.9 0h.1m6.9 0h.1',
      arrow: 'M4 12h15m-6-6 6 6-6 6',
      search: 'M16 16l5 5M18 10a8 8 0 1 1-16 0 8 8 0 0 1 16 0',
      phone: 'M7 2h10a2 2 0 0 1 2 2v16a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2Zm3 17h4',
      desktop: 'M3 4h18v13H3ZM12 17v4M8 21h8',
      paths: 'M5 17a2 2 0 1 0 .1 0M19 3a2 2 0 1 0 .1 0M7 19h10a3.5 3.5 0 0 0 0-7H7a3.5 3.5 0 0 1 0-7h10',
      lock: 'M5 10h14v11H5ZM8 10V7a4 4 0 0 1 8 0v3M12 14v3',
      globe: 'M2 12a10 10 0 1 0 20 0 10 10 0 1 0-20 0M2 12h20M12 2q-9 10 0 20 9-10 0-20',
      download: 'M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5',
      rules: 'M5 4v16m0-12h10l3 3-3 3H5M9 4l3-2',
    }[k] +
    '"/></svg>'
  const btn = (id, text, k = '', cls = '', more = '') =>
    `<button type="button" class="sc-btn ${cls}" data-sc="${id}" ${more}>${k ? icon(k) : ''}${esc(text)}</button>`
  const ib = (id, title, k, more = '') =>
    btn(id, '', k, 'sc-icon', 'aria-label="' + esc(title) + '" title="' + esc(title) + '" ' + more)
  const attr = (id) => 'data-id="' + esc(id) + '"'
  const option = (val, name, cur) =>
    `<option value="${esc(val)}" ${val === cur ? 'selected' : ''}>${esc(name)}</option>`
  const options = (map, cur) =>
    Object.entries(map)
      .map(([k, v]) => option(k, v, cur))
      .join('')
  const toggle = (key, text, on, more = '') =>
    `<label class="sc-toggle"><span>${text}</span><input type="checkbox" name="${key}" ${on ? 'checked' : ''} ${more}><i></i></label>`
  const styles = {
    balance: '综合优选',
    stable: '稳定优先',
    speed: '最低延迟',
    order: '固定顺序',
    cost: '节省流量',
  }
  const targets = { cloudflare: 'Cloudflare', github: 'GitHub', microsoft: 'Microsoft', google: 'Google' }
  const probeInfo = (h) => {
    const parts = [targets[data.preferences.target] || '测速目标']
    if (!h?.at) return parts[0] + ' · 尚未测速'
    if (h.fails) {
      parts.push(h.failure || '测速失败')
      if (/^http_\d{3}$/.test(h.reason)) {
        if (h.reason === 'http_401') parts.push('目标要求身份验证')
        else if (h.reason === 'http_403') parts.push('目标拒绝访问')
        else if (h.reason.startsWith('http_5')) parts.push('目标服务异常')
        else if (h.reason.startsWith('http_3')) parts.push('目标发生跳转')
        else parts.push('响应状态不符合预期')
      }
    } else parts.push('最近 ' + h.ms + ' ms')
    if (h.median) parts.push('中位数 ' + h.median + ' ms')
    parts.push('成功 ' + h.success + '/' + h.samples, when(h.at))
    return parts.join(' · ')
  }
  const modes = { auto: '直连优先', proxy: '公网仅代理', direct: '仅直连' }
  const tabs = {
    groups: ['节点组', 'route'],
    sources: ['机场订阅', 'subs'],
    rules: ['业务策略', 'rules'],
    paths: ['访问路径', 'paths'],
    trace: ['线路诊断', 'trace'],
    settings: ['设置', 'sliders'],
  }
  const when = (n) =>
    n
      ? new Date(n * 1000).toLocaleString('zh-CN', {
          month: '2-digit',
          day: '2-digit',
          hour: '2-digit',
          minute: '2-digit',
        })
      : '—'
  const logClock = new Intl.DateTimeFormat('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  })
  const gb = (n) => (n / 1073741824).toFixed(1) + ' GB'
  const now = () => Date.now() / 1000
  const inList = (xs, x) => xs?.includes(x)
  const uniq = (xs) => Array.from(new Set(xs.filter(Boolean)))
  const active = () => data.groups.find((g) => g.id === selected) || data.groups[0]
  const groupName = (id) => data.groups.find((g) => g.id === id)?.name || '无可用组'
  const sourceName = (id) => data.sources.find((f) => f.id === id)?.name || '—'
  const no = (t) => `<p class="sc-none">${esc(t)}</p>`
  const field = (name, html) => `<label class="sc-field"><span>${name}</span>${html}</label>`
  const inp = (key, v, extra = '') => `<input name="${key}" value="${esc(v)}" ${extra}>`
  const number = (key, v, min, max) => inp(key, v, `type="number" min="${min}" max="${max}" required`)
  const select = (key, values, v) => `<select name="${key}">${options(values, v)}</select>`
  const chips = (key, list, picked) =>
    list
      .map((v) =>
        btn(
          'chip',
          v,
          '',
          inList(picked, v) ? 'picked' : '',
          attr(v) + ` data-key="${key}" aria-pressed="${!!inList(picked, v)}"`,
        ),
      )
      .join('')
  let root,
    session,
    data,
    nodes,
    tab,
    selected,
    search,
    sort,
    limit,
    busy,
    timer,
    polling,
    toastTimer,
    editor,
    fn,
    demo,
    dirty,
    ticket,
    editorCount,
    traceTarget,
    pathTarget = 'github.com',
    pathDevice = 'phone',
    logQuery,
    latest,
    logCursor = 0,
    logEpoch = ''
  async function call(body = null, query = '') {
    const endpoint = 'smartclash' + query
    if (!solo) return api(endpoint, body, session.signal)
    const r = await fetch('/api/' + endpoint, {
      signal: session.signal,
      method: body ? 'POST' : 'GET',
      headers: { 'X-Orbit': '1', 'Content-Type': 'application/json' },
      body: body ? JSON.stringify(body) : undefined,
    })
    if (!r.ok) throw Error(await r.text())
    return r.json()
  }
  const saving = () =>
    !!data?.preferences?.lowBandwidth || (!solo && typeof state !== 'undefined' && !!state?.lowBandwidth)
  function hide() {
    clearTimeout(timer)
    clearTimeout(toastTimer)
    session?.abort()
    if (root) {
      q('dialog')?.close()
      root.onclick = root.oninput = root.onchange = null
    }
    root = session = data = nodes = editor = fn = null
    logCursor = 0
    logEpoch = ''
  }
  async function show(el) {
    hide()
    root = el
    session = new AbortController()
    root.classList.add('sc-app')
    tab = 'groups'
    selected = search = logQuery = ''
    sort = 'original'
    limit = 60
    logCursor = 0
    logEpoch = ''
    demo = dirty = busy = polling = false
    traceTarget = pathTarget = 'github.com'
    pathDevice = 'phone'
    latest = 0
    root.onclick = click
    root.oninput = input
    root.onchange = change
    document.addEventListener(
      'visibilitychange',
      () => {
        clearTimeout(timer)
        if (!document.hidden) refresh(!!data)
      },
      { signal: session.signal },
    )
    if (!solo && !state.remoteOwner && !state.pairedByLogin && !sessionStorage.orbitOperator) {
      root.innerHTML =
        no('请先验证本机操作权限，再管理智能分流。') + btn('unlock', '验证本机权限', '', 'sc-main')
      return
    }
    await refresh()
  }
  function accept(d) {
    data = d
    data.groups ||= []
    data.rules ||= []
    data.sources ||= []
    data.samples = Object.assign(Object.create(null), data.samples)
    nodes = new Map(data.sources.flatMap((s) => s.nodes.map((n) => [n.id, n])))
    selected = active()?.id || ''
    logCursor = d.eventsNext || (d.events || []).at(-1)?.seq || 0
    logEpoch = d.eventsEpoch || ''
  }
  function schedule() {
    clearTimeout(timer)
    if (root && !document.hidden)
      timer = setTimeout(() => refresh(true), saving() || tab === 'paths' ? (data?.testing ? 3000 : 15000) : data?.testing ? 900 : 1500)
  }
  const currentScope = () => (tab === 'rules' || tab === 'paths' ? 'settings' : tab)
  const editing = () => dirty || !!q('dialog[open]')
  function deferWhileEditing(snapshot) {
    if (!data || !editing()) return false
    if (snapshot.revision !== data.revision) toast('配置已在其他窗口修改，请关闭编辑器并刷新')
    return true
  }
  async function refresh(live = false) {
    if (!root || polling || busy || demo || (live && document.hidden)) return
    const s = session,
      v = latest
    const scope = currentScope()
    const checkOnly = !!data && editing()
    const query = new URLSearchParams({ live: '1', since: data?.stamp || '', scope: checkOnly ? 'settings' : scope, delta: '1' })
    if (data && !checkOnly) query.set('revision', data.revision)
    if (!checkOnly && scope === 'trace') {
      query.set('after', logCursor)
      if (logEpoch) query.set('epoch', logEpoch)
    }
    if (!checkOnly && scope === 'groups' && data?.healthStamp) {
      query.set('health', data.healthStamp)
      query.set('patch', '1')
    }
    polling = true
    try {
      const d = await call(null, (live || checkOnly) && data ? '?' + query : '')
      if (s !== session || v !== latest || d.unchanged || (live && data && scope !== currentScope())) return
      if (deferWhileEditing(d) || checkOnly) return
      if (!data || !live || d.revision !== data.revision) {
        const fresh = d.sources && d.groups ? d : await call()
        // Legacy backends need a second GET. A dialog could open while it
        // is pending, so never advance the revision behind an old form.
        if (s !== session || v !== latest || deferWhileEditing(fresh)) return
        accept(fresh)
        render()
      } else {
        const next = { ...data, ...d, pinned: d.pinned, until: d.until }
        if (d.samples) next.samples = Object.assign(Object.create(null), d.samples)
        if (d.sampleChanges) {
          Object.assign(next.samples, d.sampleChanges)
          delete next.sampleChanges
        }
        if (d.eventsDelta) {
          const count = Math.min(160, d.eventsCount ?? 160)
          next.events = d.events?.length ? [...(data.events || []), ...d.events].slice(-count) : data.events
        } else if (d.eventsReset) next.events = d.events || []
        if (d.eventsNext !== undefined) logCursor = d.eventsNext
        if (d.eventsEpoch !== undefined) logEpoch = d.eventsEpoch
        const changed = data.stamp !== next.stamp || !next.stamp || !!d.sampleChanges || !!d.samples || !!d.eventsReset
        const countersOnly = data.enabled === next.enabled && data.running === next.running &&
          data.testing === next.testing && data.progress === next.progress && data.total === next.total &&
          data.chosen?.node === next.chosen?.node && data.chosen?.why === next.chosen?.why &&
          data.exitRoute?.active === next.exitRoute?.active
        const redrawNodes = !!d.samples || !!d.sampleChanges || next.chosen?.node !== data.chosen?.node || next.pinned !== data.pinned
        const redrawGroups = !!d.members || next.chosen?.group !== data.chosen?.group
        const routeChanged = data.exitRoute?.state !== next.exitRoute?.state
        data = next
        if (routeChanged) {
          showExit()
          q('.sc-paths')?.refreshPath?.()
        }
        if (changed) {
          const warning = q('.sc-runtime-warning')
          if (warning) {
            warning.hidden = !data.warning
            warning.textContent = data.warning
          }
          if (countersOnly) updateMeter()
          else updateHeader()
          if (tab === 'groups') {
            if (redrawGroups) paintRail()
            if (redrawNodes) paintNodes()
          }
          if (tab === 'trace') paintLog(d.eventsDelta ? d.events || [] : null)
        }
      }
    } catch (e) {
      if (s !== session) return
      if (!data)
        root.innerHTML =
          no(e.message) +
          (e.message.includes('停用')
            ? '<a href="#plugins" class="sc-btn">前往插件管理</a>'
            : btn('reload', '重试', 'sync'))
      else toast('更新失败，已保留当前数据')
    } finally {
      if (s === session) {
        polling = false
        if (scope !== currentScope()) refresh(true)
        else schedule()
      }
    }
  }
  function toast(msg) {
    const t = q('.sc-toast')
    if (!t) return
    clearTimeout(toastTimer)
    t.textContent = msg
    t.hidden = false
    toastTimer = setTimeout(() => (t.hidden = true), 3300)
  }
  async function action(op, extra = {}, message = '', next = null) {
    if (busy) return
    const s = session
    busy = true
    latest++
    const submit = q('dialog [type=submit]')
    if (submit) {
      submit.disabled = true
      submit.dataset.original = submit.textContent
      submit.textContent = '处理中…'
    }
    root.setAttribute('aria-busy', 'true')
    try {
      const d = await call({ op, revision: data.revision, ...extra })
      if (s !== session) return
      if (op === 'preview') {
        preview(d, extra)
        return
      }
      accept(d)
      if (next) next(d)
      dirty = false
      close()
      render()
      if (message) toast(message)
    } catch (e) {
      if (s === session) error(e.message)
    } finally {
      if (s === session) {
        busy = false
        root.removeAttribute('aria-busy')
        if (submit?.isConnected) {
          submit.disabled = false
          submit.textContent = submit.dataset.original
        }
        schedule()
      }
    }
  }
  function error(message) {
    const a = q('dialog[open] .sc-error')
    if (a) a.textContent = message
    else toast(message)
  }
  function close() {
    q('dialog')?.close()
    editor = fn = null
    ticket = null
  }
  function dialog(title, body, save, callback, danger = false) {
    const d = q('dialog')
    fn = callback
    d.innerHTML = `<form><header><h2>${esc(title)}</h2>${ib('close', '关闭', 'close')}</header><div class="sc-body">${body}</div><div class="sc-error" role="alert"></div><footer>${btn('close', '取消')}<button class="sc-btn ${danger ? 'sc-danger' : 'sc-main'}" type="submit">${esc(save)}</button></footer></form>`
    d.oncancel = (e) => {
      e.preventDefault()
      if (!busy) cancel()
    }
    d.querySelector('form').onsubmit = (e) => {
      e.preventDefault()
      if (busy) return
      const f = new FormData(e.target)
      fn?.(f)
    }
    if (!d.open) d.showModal()
    d.querySelector('.sc-body').scrollTop = 0
  }
  function cancel() {
    const t = ticket
    close()
    if (t) action('cancel', { ticket: t })
  }
  function ask(title, body, save, cb, danger = false) {
    dialog(title, '<p>' + esc(body) + '</p>', save, cb, danger)
  }
  function connectionStats() {
    const total = data.direct + data.proxied
    return `<div class="sc-meter" title="本次运行成功的连接，点击查看线路诊断"><button data-sc="tab" data-id="trace"><span>直连 <b>${data.direct}</b></span><span>代理 <b>${data.proxied}</b></span><i><em style="width:${total ? (100 * data.direct) / total : 0}%"></em>${total ? '<u></u>' : ''}</i></button></div>`
  }
  function updateMeter() {
    const meter = q('.sc-meter')
    if (!meter) return
    const total = data.direct + data.proxied
    const [direct, proxied] = meter.querySelectorAll('b')
    if (direct.textContent === String(data.direct) && proxied.textContent === String(data.proxied)) return
    direct.textContent = data.direct
    proxied.textContent = data.proxied
    const bar = meter.querySelector('i')
    bar.querySelector('em').style.width = (total ? (100 * data.direct) / total : 0) + '%'
    if (total && !bar.querySelector('u')) bar.append(document.createElement('u'))
    if (!total) bar.querySelector('u')?.remove()
  }
  function updateHeader() {
    const h = q('.sc-header')
    if (!h) return
    h.innerHTML = `<div class="sc-flex"><img alt="" width="42" height="42" src="${solo ? '/mark.svg' : '/sc-mark.svg'}"><div><h2>SmartClash</h2><small>${modes[data.preferences.mode]} · ${data.core ? '已找到 Mihomo' : '未找到 Mihomo'}</small></div></div>
 ${data.groups.length ? connectionStats() : ''}<div class="sc-flex sc-state"><button data-sc="copy" class="sc-addr" title="复制 HTTP 代理地址">127.0.0.1:${data.preferences.port} ${icon('copy', 13)}</button>${ib('reload', '刷新', 'sync')}<button role="switch" type="button" aria-checked="${data.enabled}" data-sc="switch" class="sc-power ${data.running ? 'on' : ''}">${data.running ? '运行中' : data.enabled ? '启动失败' : '未启动'}<i></i></button></div>`
    const mark = q('.sc-choice')
    if (mark) mark.innerHTML = statusLine()
    const t = q('[data-sc=measure]')
    if (t) {
      t.textContent = data.testing ? '停止 · ' + data.progress + '/' + data.total : '组内测速'
    }
  }
  function statusLine() {
    if (data.running && data.preferences.mode === 'auto' && data.preferences.followExit && data.exitRoute?.active)
      return '<span class="sc-dot"></span><strong>跟随 Tailscale 出口</strong><small>本机公网连接跳过代理节点</small>'
    let n = nodes.get(data.chosen.node)
    return `<span class="sc-dot"></span><span>${data.running ? '默认策略' : '选线预览'}</span><strong>${modes[data.preferences.mode]}</strong>${data.preferences.mode !== 'direct' ? icon('arrow') + '<b>' + esc(n ? n.name : '暂无候选') + '</b>' : ''}<small>${esc(data.preferences.mode === 'direct' ? '不使用节点' : data.chosen.why)}</small>`
  }
  function render() {
    root.innerHTML = `<div class="sc-header"></div><div class="sc-tabs">${Object.entries(tabs)
      .map(([id, [label, k]]) => btn('tab', label, k, id === tab ? 'picked' : '', attr(id)))
      .join('')}</div>
 <div class="sc-runtime-warning sc-caution" ${data.warning ? '' : 'hidden'}>${esc(data.warning || '')}</div>
 <div class="sc-page"></div><dialog class="sc-modal"></dialog><div role="status" class="sc-toast" hidden></div>`
    updateHeader()
    const bar = q('.sc-tabs'), current = bar.querySelector('.picked')
    if (current && bar.scrollWidth > bar.clientWidth)
      bar.scrollLeft = current.getBoundingClientRect().left - bar.getBoundingClientRect().left - (bar.clientWidth - current.offsetWidth) / 2
    const page = q('.sc-page')
    if (tab === 'groups') groupsPage(page)
    if (tab === 'sources') sourcePage(page)
    if (tab === 'rules') rulesPage(page)
    if (tab === 'trace') tracePage(page)
    if (tab === 'settings') settingsPage(page)
    if (tab === 'paths') pathsPage(page)
    showExit()
  }
  function landscape() {
    return `<svg class="sc-art" viewBox="0 0 600 290" fill="none" aria-hidden="true">
 <defs><radialGradient id="scHalo"><stop stop-color="#ab8cff" stop-opacity=".28"/><stop offset="1" stop-color="#9171ff" stop-opacity="0"/></radialGradient><linearGradient id="scPath"><stop stop-color="#b69eff"/><stop offset="1" stop-color="#46dfc4"/></linearGradient><linearGradient id="scHills" x2="0" y2="1"><stop stop-color="#9980fa" stop-opacity=".5"/><stop offset="1" stop-color="#705ed1" stop-opacity="0"/></linearGradient></defs>
 <ellipse cx="326" cy="147" rx="270" ry="144" fill="url(#scHalo)"/>
 ${Array.from({ length: 72 }, (_, i) => `<circle cx="${60 + ((i * 231) % 529)}" cy="${15 + ((i * 91) % 162)}" r="${i % 9 ? 0.7 : 1.5}" fill="currentColor" opacity="${((i % 6) + 1) / 10}"/>`).join('')}
 ${Array.from({ length: 26 }, (_, i) => `<path stroke="url(#scHills)" opacity="${0.94 - i / 30}" d="M0 ${194 + i * 2} Q115 ${120 + i * 5} 214 ${204 + i * 3} T407 ${177 + i * 3} T600 ${166 + i * 5}"/>`).join('')}
 <path d="M84 190 Q212 -10 327 123 T541 111" stroke="url(#scPath)" stroke-width="2.5" />
 <path d="M84 190 Q300 249 327 123 Q393 18 541 111 M84 190 Q213 105 327 123" stroke="currentColor" stroke-dasharray="3 6" opacity=".55"/>
 ${[
   [84, 190],
   [327, 123],
   [541, 111],
 ]
   .map(
     ([x, y], i) =>
       `<g transform="translate(${x} ${y})" fill="${i === 2 ? '#62ecd1' : '#b69aff'}"><circle r="23" opacity=".09"/><circle class="sc-pulse" r="14" opacity=".2"/><circle r="7"/><circle r="3" fill="#fff"/></g>`,
   )
   .join('')}
 </svg>`
  }
  function groupsPage(p) {
    if (!data.groups.length) {
      p.innerHTML = `<div class="sc-intro"><section><small>SMARTCLASH &nbsp; / &nbsp; 01</small><h2>${nodes.size ? '把喜欢的节点放在一起' : '从一份订阅开始'}</h2>
 <p>${nodes.size ? '按地区多选，或单独指定节点。' : '批量导入机场，混搭不同地区的节点。'}<br>直连失败时优先尝试组内线路，整组超限再切换。</p><div class="sc-flex">${nodes.size ? btn('new', '新建节点组', 'plus', 'sc-main') : btn('import', '导入订阅', 'plus', 'sc-main')}${btn('demo', '预演线路切换', 'route')}</div></section>${landscape()}</div>
 <div class="sc-note">${icon('sliders')}<span>${solo ? '在桌面托盘中可选择设置系统代理。' : '与原 Mihomo 控制台独立运行。'} 默认仅监听本机，启用前不会更改网络。</span></div>`
      return
    }
    p.innerHTML = `<div class="sc-wide sc-brief"><div class="sc-choice">${statusLine()}</div><div class="sc-flex">${btn('demo', '预演切换', 'route')}${btn('new', '新建组', 'plus', 'sc-main')}</div></div>
 <div class="sc-layout"><aside><div class="sc-wide"><small>从上到下优先</small><small>${data.groups.length} 组</small></div><div class="sc-rail"></div></aside><section class="sc-table"></section></div>`
    paintRail()
    paintTable()
  }
  function paintRail() {
    const rail = q('.sc-rail')
    if (!rail) return
    let left = rail.scrollLeft
    rail.innerHTML = data.groups
      .map(
        (g, i) => `<div class="sc-group ${g.id === selected ? 'picked' : ''}">
 <button data-sc="group" type="button" ${attr(g.id)}><small>${String(i + 1).padStart(2, '0')}</small><span><b>${esc(g.name)}</b><small>${data.members[g.id]?.length || 0} 个节点 · ≤ ${g.limit} ms</small></span>${data.chosen.group === g.id && data.preferences.mode !== 'direct' ? '<i class="sc-dot"></i>' : ''}</button>
 <div>${ib('up', '上移', 'up', attr(i) + (i === 0 ? ' disabled' : ''))}${ib('down', '下移', 'down', attr(i) + (i + 1 === data.groups.length ? ' disabled' : ''))}</div></div>`,
      )
      .join('')
    rail.scrollLeft = left
  }
  function paintTable() {
    const g = active()
    q('.sc-table').innerHTML =
      `<div class="sc-wide"><div><h3>${esc(g.name)}</h3><small>${styles[g.style]} · ${g.auto ? '自动收录' : '手动选择'} · <span id="sc-count"></span></small></div><div class="sc-flex">${btn('edit', '编辑', 'edit')}${btn('measure', data.testing ? '停止 · ' + data.progress + '/' + data.total : '组内测速', 'bolt', 'sc-tint')}</div></div>
 <div class="sc-find"><label>${icon('search')}<input type="search" id="sc-search" placeholder="搜索节点、机场或协议" value="${esc(search)}"></label>${select('sort', { original: '原始顺序', delay: '中位延迟', name: '名称排序' }, sort)}</div>
 <div class="sc-nodes"></div>`
    paintNodes()
  }
  function paintNodes() {
    const table = q('.sc-nodes')
    if (!table) return
    const g = active(),
      match = search.trim().toLowerCase()
    const members = data.members[g.id] || []
    // The default view already has a stable order. Expand only visible rows.
    const partial = !match && sort === 'original'
    const list = (partial ? members.slice(0, limit) : members)
      .map((id) => nodes.get(id))
      .filter(
        (n) =>
          n &&
          (!match ||
            [n.name, n.region, n.city, n.type, sourceName(n.source)]
              .join(' ')
              .toLowerCase()
              .includes(match)),
      )
    const total = partial ? members.length : list.length
    const at = Math.floor(now())
    const stale = (h) => at - h.at > Math.max(180, data.preferences.interval * 6)
    const delay = (id) => {
      let h = data.samples[id]
      return h?.ms && !h.fails && !stale(h) ? h.median || h.ms : Infinity
    }
    if (sort === 'delay') list.sort((a, b) => delay(a.id) - delay(b.id))
    if (sort === 'name') list.sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
    q('#sc-count').textContent = (targets[data.preferences.target] || '测速') + ' · ' + (data.good[g.id] || 0) + ' 个达标'
    table.innerHTML =
      list
        .slice(0, limit)
        .map((n) => {
          const h = data.samples[n.id],
            hold = h?.avoid > now(),
            picked =
              n.id === data.chosen.node &&
              data.chosen.group === g.id &&
              data.preferences.mode !== 'direct'
          const expired = h && stale(h)
          const state = hold
            ? '已暂避'
            : !h?.at
              ? '待测'
              : expired
                ? '待复测'
                : h.fails
                  ? h.failure || '测速失败'
                  : h.ms + ' ms'
          return `<div class="sc-node ${picked ? 'preferred' : ''}">
 <button type="button" data-sc="node" ${attr(n.id)}><span>${esc(n.name)}${n.id === data.pinned ? icon('bolt', 13) : ''}</span><small>${esc(sourceName(n.source))} · ${esc(n.city || n.region || '待分类')} · ${esc(n.type)}${n.udp ? ' · UDP' : ''}${n.rate ? ' · ' + n.rate + '×' : ''}</small></button>
 <span class="sc-bars">${(h?.history || []).map((t) => `<i style="height:${t ? Math.min(20, 4 + t / 22) : 4}px;background:${!t || t > g.limit ? 'var(--sc-warn)' : 'var(--sc-mint)'}"></i>`).join('')}</span>
 <button type="button" class="sc-lat ${state.endsWith('ms') ? (h.ms <= g.limit ? 'good' : 'slow') : h?.fails && !hold && !expired ? 'slow' : ''}" data-sc="single" title="${esc(probeInfo(h))} · 单独测速" aria-label="${esc(n.name + ' · ' + state + ' · 单独测速')}" ${attr(n.id)}>${esc(state)}</button>${ib('node', '节点操作', 'dots', attr(n.id))}</div>`
        })
        .join('') || no(match ? '没有匹配的节点' : '没有可用节点，检查订阅和组内筛选条件')
    if (total > limit)
      table.insertAdjacentHTML(
        'beforeend',
        btn('more', '继续显示 · 剩余 ' + (total - limit) + ' 个', 'down'),
      )
  }
  function sourcePage(p) {
    p.innerHTML =
      `<div class="sc-wide sc-section"><div><h3>机场订阅</h3><small>${data.sources.length} 个来源 · ${nodes.size} 个节点</small></div>${btn('import', '导入订阅', 'plus', 'sc-main')}</div>` +
      (data.sources
        .map((f) => {
          const quota = f.quota
          return `<div class="sc-source"><div><h3>${esc(f.name)} ${f.disabled ? '<small>已暂停</small>' : ''}</h3><small>${f.remote ? '远程订阅' : '本地导入'} · ${f.nodes.length} 个节点 · ${when(f.updated)}</small><p>${esc(
            uniq(f.nodes.map((n) => n.region))
              .slice(0, 12)
              .join(' · ') || '未识别地区',
          )}</p></div>
 <div>${quota.total ? '<progress value="' + quota.used + '" max="' + quota.total + '"></progress><small>' + gb(quota.used) + ' / ' + gb(quota.total) + '</small>' : '<small>流量信息未知</small>'}${quota.expire ? '<small>到期 ' + new Date(quota.expire * 1000).toLocaleDateString() + '</small>' : ''}</div>
 <div class="sc-flex">${f.remote ? ib('update', '更新订阅', 'sync', attr(f.id)) : ''}${btn('source', f.disabled ? '恢复' : '暂停', '', '', attr(f.id))}${ib('rename', '重命名', 'edit', attr(f.id))}${ib('remove', '移除订阅', 'close', attr(f.id))}</div></div>`
        })
        .join('') || no('还没有订阅，可以粘贴多个订阅地址或导入本地配置文件。')) +
      '<p class="sc-note">自动更新只在代理运行且开启同步时执行。节点数量骤减或组被清空时，会保留原配置。</p>'
  }
  function importer() {
    dialog(
      '导入订阅',
      `<p>每行一个 HTTPS 订阅地址。也可以选择本地 Clash YAML，或直接粘贴节点链接和 Base64 内容。</p>
 ${field('来源名称 · 单份订阅可选', inp('name', '', 'placeholder="如 主力机场" maxlength="48" autocomplete="off"'))}
 <textarea autocomplete="off" name="data" spellcheck="false" placeholder="https://…&#10;https://…" required></textarea>
 <label class="sc-file">${icon('plus')}选择本地文件<input type="file" accept=".yaml,.yml,.txt,.json,.conf" id="sc-file"></label>
 <small>凭据保存在本机配置目录。原始地址不会回显，请仅导入可信来源。</small>`,
      '预览节点',
      (f) => action('preview', { data: f.get('data'), name: f.get('name') }),
    )
  }
  function preview(d, submitted) {
    const issues = d.failures || []
    const failed = issues.map((f) => '第 ' + f.line + ' 行 · ' + f.reason)
    if (!d.sources?.length || !d.ticket) {
      ticket = null
      error(failed.join('　') || '没有可导入的订阅，请检查链接。')
      return
    }
    ticket = d.ticket
    dialog(
      '确认订阅变更',
      (issues.length
        ? '<p class="sc-warn">' + failed.map(esc).join('<br>') + '</p>' + btn('fix-feed', '返回修改链接')
        : '') +
      d.sources
        .map(
          (s) =>
            `<div class="sc-review"><b>${esc(s.name)}</b><p>${s.count} 个节点 · 新增 ${s.added} · 移除 ${s.removed}</p><small>${Object.entries(
              s.regions,
            )
              .map(([k, v]) => esc(k || '待分类') + ' ' + v)
              .join('　')}</small>${s.names?.length ? '<details class="sc-names"><summary>查看节点名称</summary>' + s.names.map(esc).join('<br>') + '</details>' : ''}</div>`,
        )
        .join('') +
        (d.empty?.length
          ? '<p class="sc-warn">更新后将为空的组 · ' + esc(d.empty.join('、')) + '</p>'
          : '') +
        (d.report.skipped || d.report.duplicate
          ? '<p>跳过 ' +
            d.report.skipped +
            ' 条不支持记录，合并 ' +
            d.report.duplicate +
            ' 条重复记录。</p>'
          : '') +
        (!data.groups.length ? '<p>首次导入会创建「全部线路」组，可再按地区或单个节点调整。</p>' : '') +
        (data.running ? '<p>应用订阅将更换代理内核，正在使用代理的连接可能中断。</p>' : ''),
      issues.length ? '只导入可用订阅' : '确认导入',
      () =>
        action('apply', { ticket }, '订阅已保存', () => {
          tab = 'groups'
        }),
    )
    const back = q('dialog [data-sc="fix-feed"]')
    if (back) back.onclick = (event) => {
      event.stopPropagation()
      if (busy) return
      importer()
      q('dialog [name="data"]').value = submitted.data || ''
      q('dialog [name="name"]').value = submitted.name || ''
    }
  }
  function editorGroup(create) {
    const start = create ? { id: '', name: '', style: 'balance', auto: true, limit: 180 } : active()
    editor = structuredClone(start)
    for (const k of ['regions', 'sources', 'include', 'exclude']) editor[k] ||= []
    editorCount = 80
    const fieldset = `<div class="sc-pair">${field('名称', inp('name', start.name, 'required maxlength="48" placeholder="日美混合"'))}${field('组内策略', select('style', styles, start.style))}</div>
 <div class="sc-pair">${field('延迟上限 · ms', number('limit', start.limit, 1, 5000))}${toggle('auto', '自动收录', start.auto)}</div>
 <div class="sc-filter"><span>来源 · 不选即全部</span><div class="sc-chips">${data.sources.map((f) => btn('chip', f.name, '', inList(editor.sources, f.id) ? 'picked' : '', attr(f.id) + ' data-key="sources"')).join('')}</div>
 <span>地区或城市 · 可混选，留空即全部</span><div class="sc-chips">${chips('regions', uniq(['日本', '美国', '凤凰城', '香港', '新加坡', ...editor.regions, ...Array.from(nodes.values()).flatMap((n) => [n.region, n.city])]), editor.regions)}</div></div>
 <div class="sc-wide sc-results"><b id="sc-match"></b>${btn('reset', '清除手动例外')}</div>
 <small>勾选可额外加入其他地区的节点，取消勾选会一直排除。停用自动收录会固定目前的成员。</small>
 <div class="sc-find"><input type="search" id="sc-finder" placeholder="查找要额外加入或排除的节点"></div>
 <div id="sc-picks"></div>
 ${create ? '' : btn('deleteGroup', '删除此组', '', 'sc-link-danger')}`
    dialog(create ? '新建节点组' : '编辑节点组', fieldset, '保存节点组', (f) => {
      if (!chosenIds().length) return error('请至少选择一个启用中的节点')
      const g = { ...editor, name: f.get('name').trim(), limit: +f.get('limit'), style: f.get('style') }
      const list = data.groups.slice()
      if (create) {
        const fallback = list.findIndex((x) => x.auto && !x.regions?.length && !x.sources?.length)
        list.splice(fallback < 0 ? list.length : fallback, 0, g)
      } else list[list.findIndex((x) => x.id === g.id)] = g
      const i = list.indexOf(g)
      action('groups', { groups: list }, '节点组已保存', (d) => {
        selected = d.groups[i].id
        search = ''
        limit = 60
      })
    })
    paintPicks()
  }
  function chosenIds() {
    const incl = new Set(editor.include),
      excl = new Set(editor.exclude),
      src = new Set(editor.sources),
      geo = new Set(editor.regions)
    const off = new Set(data.sources.filter((s) => s.disabled).map((s) => s.id))
    return Array.from(nodes.values())
      .filter(
        (n) =>
          !off.has(n.source) &&
          !excl.has(n.id) &&
          (incl.has(n.id) ||
            (editor.auto &&
              (!src.size || src.has(n.source)) &&
              (!geo.size || geo.has(n.region) || geo.has(n.city)))),
      )
      .map((n) => n.id)
  }
  function paintPicks() {
    const chosen = new Set(chosenIds()),
      find = q('#sc-finder').value.trim().toLowerCase()
    q('#sc-match').textContent = '已选 ' + chosen.size + ' 个节点'
    q('.sc-filter').hidden = !editor.auto
    const matches = Array.from(nodes.values()).filter(
      (n) =>
        !find || [sourceName(n.source), n.name, n.region, n.city].join(' ').toLowerCase().includes(find),
    )
    const list = q('#sc-picks'),
      top = list.scrollTop
    const off = new Set(data.sources.filter((s) => s.disabled).map((s) => s.id))
    list.innerHTML =
      matches
        .slice(0, editorCount)
        .map(
          (n) =>
            `<label class="sc-pick"><input type="checkbox" name="member" value="${esc(n.id)}" ${chosen.has(n.id) ? 'checked' : ''} ${off.has(n.source) ? 'disabled' : ''}><span>${esc(n.name)}<small>${esc(sourceName(n.source))}</small></span><small>${off.has(n.source) ? '来源已停用' : editor.exclude.includes(n.id) ? '已排除' : editor.include.includes(n.id) ? '手动加入' : esc(n.city || n.region || '待分类')}</small></label>`,
        )
        .join('') + (matches.length > editorCount ? btn('showPicks', '继续显示', 'down') : '') ||
      no('没有匹配的节点')
    list.scrollTop = top
  }
  function rulesPage(p) {
    p.innerHTML =
      `<div class="sc-wide sc-section"><div><h3>业务策略</h3><small>仅影响需要代理的连接。更具体的域名优先匹配。</small></div>${btn('rule', '添加策略', 'plus', 'sc-main')}</div>` +
      (data.rules
        .map(
          (r, i) =>
            `<div class="sc-wide sc-line"><div><b>${esc(r.site)}</b><small>${r.groups.map((g) => esc(groupName(g))).join(' → ')}</small></div><div class="sc-flex">${ib('rule', '编辑', 'edit', attr(i))}${ib('deleteRule', '移除', 'close', attr(i))}</div></div>`,
        )
        .join('') || no('没有单独指定的业务，所有目标使用节点组的默认顺序。')) +
      `<p class="sc-note">可以把多个常用域名交给同一组。只指定一个组时，组内没有可用节点也不会跨到其他组。</p>`
  }
  function editRule(i) {
    if (!data.groups.length) return toast('请先设置节点组')
    const r = data.rules[i] || { site: '', groups: [data.groups[0].id] }
    const selectedRules = r.groups.slice()
    dialog(
      i < 0 ? '添加业务策略' : '编辑业务策略',
      field(
        '域名或 IP · 包含子域名',
        inp('site', r.site, 'required placeholder="github.com" autocomplete="off"'),
      ) +
        `<div class="sc-chips">${['github.com', 'docker.io', 'chatgpt.com', 'openai.com', 'claude.ai'].map((k) => btn('site', k, '', '', attr(k))).join('')}</div>
 <p>按希望使用的顺序点选节点组，再点一次可移除。</p><div id="sc-order" class="sc-chips"></div>`,
      '保存策略',
      (f) => {
        let site = f.get('site').trim().toLowerCase()
        if (!selectedRules.length) return error('请至少选择一个组')
        const list = data.rules.slice()
        list[i < 0 ? list.length : i] = { site, groups: selectedRules }
        action('rules', { rules: list }, '业务策略已保存')
      },
    )
    function picks() {
      q('#sc-order').innerHTML = data.groups
        .map((g) => {
          const k = selectedRules.indexOf(g.id)
          return btn(
            'order',
            (k >= 0 ? k + 1 + ' · ' : '') + g.name,
            '',
            k >= 0 ? 'picked' : '',
            attr(g.id),
          )
        })
        .join('')
    }
    picks()
    q('#sc-order').onclick = (e) => {
      const b = e.target.closest('button')
      if (!b) return
      let j = selectedRules.indexOf(b.dataset.id)
      if (j < 0) selectedRules.push(b.dataset.id)
      else selectedRules.splice(j, 1)
      picks()
    }
  }
  function exitMessage() {
    const route = data?.exitRoute
    if (typeof data?.preferences?.followExit !== 'boolean') return '当前后台暂不支持出口协同'
    if (!data.preferences.followExit) return '出口协同已关闭'
    if (data.preferences.mode !== 'auto') return '仅在直连优先模式下跟随系统出口'
    return route?.reason || '等待本机 Tailscale 状态'
  }
  function showExit() {
    const status = q('#sc-exit-status')
    if (!status) return
    status.textContent = exitMessage()
    status.classList.toggle('sc-following', !!data.exitRoute?.active && data.preferences.mode === 'auto')
  }

  // The preview is deliberately local. A typed hostname never becomes a
  // browser fetch, a lookup or a query-string parameter in a server log.
  function pathDomain(raw) {
    const name = raw.trim().replace(/\.$/, '')
    if (!name || !/^[\p{L}\p{M}\p{N}.-]+$/u.test(name)) return ''
    try {
      const host = new URL('https://' + name).hostname
      if (host.length > 253 || /^\d+(\.\d+)*$/.test(host)) return ''
      return host.split('.').every((s) => /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(s)) ? host : ''
    } catch {
      return ''
    }
  }
  async function pathsPage(el) {
    const panel = document.createElement('div')
    panel.className = 'sc-paths'
    el.replaceChildren(panel)
    panel.innerHTML = no('正在读取这台主机上的清单…')
    let plan
    try {
      plan = await call(null, '?dnsPlan=1')
      if (!plan.policy || !Array.isArray(plan.protected)) throw Error('请升级共享后台后再管理分流清单')
    } catch (e) {
      if (panel.isConnected) panel.innerHTML = no(e.message) + btn('reload', '重新读取', 'sync')
      return
    }
    if (!panel.isConnected) return
    panel.innerHTML = `<div class="sc-wide sc-section sc-path-title"><div><h3>访问路径预演</h3>
      <small>只在浏览器内推演，不会访问目标。清单需部署到网关后生效。</small></div>
      <span id="sc-exit-status"></span></div>
      <form class="sc-path-tools">
        <select aria-label="访问设备" name="device">${options({ phone: 'iPhone · 按需分流', desk: '电脑 · 本机代理', exit: '设备 · 已选出口' }, 'phone')} </select>
        <label>${icon('search')}<input name="domain" aria-label="目标域名" autocomplete="off" autocapitalize="none" spellcheck="false" inputmode="url" maxlength="253" placeholder="输入域名，例如 github.com" value="github.com"></label>
        <button class="sc-btn sc-main" type="submit">预演路径 ${icon('arrow')}</button>
      </form>
      <div class="sc-path-examples"><small>试一试</small>${['github.com', 'registry-1.docker.io', 'www.baidu.com', 'nas.ts.net'].map((host) => btn('example', host, '', '', attr(host))).join('')}</div>
      <div id="sc-path-preview" role="status"></div>
      <div class="sc-path-choices"></div>
      <div class="sc-wide sc-path-title sc-section"><div><h3>网关清单 <span id="sc-path-count"></span></h3>
      <small>包含所列域名及全部子域名。改动自动保存到本机草稿。<span id="sc-saved" role="status"></span></small></div>
      <div class="sc-flex">${btn('path-read', '重新读取', 'sync')}${btn('path-export', '导出清单', 'download', 'sc-tint')}</div></div>
      <div id="sc-path-error" class="sc-error" role="alert" hidden></div>
      <div id="sc-path-list"></div>
      <details class="sc-path-help"><summary>如何在网关试用</summary><p>导出后，用 Orbit 的 deploy/dns-split 工具校验清单，指定真实解析器和私域解析器，在网关回环端口试跑。确认虚拟地址能回到签发它的 Mihomo 实例，再接入试点设备。导出文件含你填写的域名，请妥善保管。</p></details>`
    const find = (s) => panel.querySelector(s)
    const form = find('form'), input = form.elements.domain, device = form.elements.device
    input.value = pathTarget
    device.value = pathDevice
    const labels = { gatewayDomains: '交给网关', privateDomains: '私域保护' }
    const suffix = (value, domain) => value === domain || value.endsWith('.' + domain)
    const match = (name) => {
      if (!name.includes('.') || plan.protected.some((s) => suffix(name, s))) return 'protected'
      for (const k of Object.keys(labels)) if (plan.policy[k].some((s) => suffix(name, s))) return k
      return ''
    }
    let pending = false
    function preview() {
      pathTarget = input.value
      pathDevice = device.value
      const name = pathDomain(input.value)
      const box = find('#sc-path-preview'), choices = find('.sc-path-choices')
      if (!name) {
        box.innerHTML = no('请输入域名，不含网址前缀、端口、IP 或路径。')
        choices.replaceChildren()
        return
      }
      const kind = match(name)
      const phone = device.value === 'phone', exit = device.value === 'exit'
      const start = phone ? 'iPhone' : exit ? '已选出口的设备' : '电脑'
      let via, end, hint
      if (kind === 'protected' || kind === 'privateDomains') {
        via = '私域策略'
        end = '私域保护'
        hint = !phone && !exit
          ? '此清单仅保护网关 DNS。电脑使用本机代理时仍须配置系统私域解析，草稿不会改动本机策略。'
          : '网关仅使用指定的私域解析器，未配置时拒绝请求。MagicDNS 由 Tailscale 管理。'
      } else if (exit) {
        via = 'Tailscale 出口'
        end = '出口侧出网'
        hint = '假设出口使用真实地址解析。具体线路由出口决定，更细的虚拟地址子网路由可能优先。'
      } else if (!phone) {
        if (data.preferences.mode === 'proxy') {
          via = '本机 SmartClash'
          end = '指定节点组'
        } else if (data.preferences.mode === 'direct') {
          via = '系统解析'
          end = '按系统路由连接'
        } else if (data.exitRoute?.active && data.preferences.followExit) {
          via = '系统出口'
          end = '跳过本机节点'
        } else {
          via = '直连优先'
          end = '失败后尝试节点组'
        }
        const fallback = data.preferences.mode === 'auto' && !(data.exitRoute?.active && data.preferences.followExit)
        if (fallback || data.preferences.mode === 'proxy') {
          let rule
          for (const r of data.rules) if (suffix(name, r.site) && (!rule || rule.site.length < r.site.length)) rule = r
          const groups = rule ? rule.groups.map(groupName) : data.groups.map((g) => g.name)
          hint = groups.length
            ? (rule ? '匹配 ' + rule.site : '默认顺序') + ' · ' + groups.join(' → ') + '。节点可用性以实际连接为准。'
            : '还没有节点组。' + (fallback ? '直连失败后暂时没有备用线路。' : '请先导入订阅并选择节点。')
          if (!groups.length) end = fallback ? '暂无备用线路' : '暂无可用节点'
        } else hint = via === '系统出口' ? '系统必须提供真实地址。只有虚拟地址时会报告失败，不会再次套用本机代理。' : '仅使用系统路由，本机不选择代理节点。'
        if (!data.running) hint = '本机代理尚未运行，以下为启动后的预估。' + hint
      } else if (kind === 'gatewayDomains') {
        via = 'Mihomo DNS'
        end = '网关选线'
        hint = '网关签发虚拟地址时，手机需有通往同一实例的子网路由。实际出站由网关规则决定。'
      } else {
        via = '真实地址'
        end = '手机直接连接'
        hint = '手机获得真实地址后自行连接。直连失败时，网关无法替手机重试。'
      }
      const steps = [[start, '访问设备', phone ? 'phone' : 'desktop'], [via, '处理方式', 'route'], [end, '预计路径', 'globe']]
      box.innerHTML = `<div class="sc-route-line">${steps.map(([title, sub, glyph]) => `<div><i>${icon(glyph, 21)}</i><span><small>${sub}</small><b>${esc(title)}</b></span></div>`).join('<em></em>')}</div><p><b>${esc(name)}</b> · ${esc(hint)}</p>`
      const blocked = kind === 'protected'
      const active = kind && !blocked && plan.policy[kind].find((d) => suffix(name, d))
      choices.innerHTML = blocked ? '<small>内置保护域名，已排除网关分流</small>' : active ?
        `<small>匹配 ${labels[kind]} · ${esc(active)}</small>${btn('path-remove', '移除规则', 'close', '', attr(active))}` :
        `<small>将此域名加入清单</small>${btn('path-add', '交给网关', 'plus', 'sc-tint', attr('gatewayDomains'))}${btn('path-add', '私域保护', 'lock', '', attr('privateDomains'))}`
    }
    function list() {
      const rows = Object.keys(labels).flatMap((key) => plan.policy[key].map((domain) =>
        `<div class="sc-path-row">${btn('example', domain, '', '', attr(domain))}<span>${labels[key]}</span>${ib('path-remove', '移除 ' + domain, 'close', attr(domain))}</div>`))
      find('#sc-path-count').textContent = rows.length + ' / 128'
      find('#sc-path-list').innerHTML = rows.join('') || no('尚未添加域名。默认按真实地址解析，内置保护规则始终优先。')
    }
    const warn = (message = '') => {
      const box = find('#sc-path-error')
      box.textContent = message
      box.hidden = !message
    }
    async function save(policy) {
      pending = true
      find('#sc-saved').textContent = ''
      warn()
      panel.setAttribute('aria-busy', 'true')
      try {
        const result = await call({ revision: plan.revision, policy }, '?dnsPlan=1')
        if (!panel.isConnected) return
        if (!result.policy) throw Error('无法确认保存结果，请重新读取')
        plan = result
        list()
        preview()
        find('#sc-saved').textContent = ' 已保存 ✓'
      } catch (e) {
        if (panel.isConnected) {
          warn(e.message)
          find('#sc-path-error').scrollIntoView({ block: 'nearest' })
        }
      } finally {
        pending = false
        panel.removeAttribute('aria-busy')
      }
    }
    form.onsubmit = (e) => { e.preventDefault(); preview() }
    device.onchange = preview
    input.oninput = () => {
      warn()
      preview()
    }
    panel.onclick = (e) => {
      const b = e.target.closest('[data-sc]')
      if (!b) return
      e.stopPropagation()
      if (pending) return
      const { sc, id } = b.dataset
      if (sc === 'example') {
        input.value = id
        preview()
        input.focus()
      } else if (sc === 'path-read') pathsPage(el)
      else if (sc === 'path-export') {
        const link = document.createElement('a')
        link.href = URL.createObjectURL(new Blob([JSON.stringify(plan.policy, null, 2)], {type: 'application/json'}))
        link.download = 'orbit-dns-policy.json'
        link.click()
        setTimeout(() => URL.revokeObjectURL(link.href), 1000)
      } else if (sc === 'path-add') {
        const name = pathDomain(input.value)
        if (name && !match(name)) save({...plan.policy, [id]: [...plan.policy[id], name]})
      } else if (sc === 'path-remove') {
        const key = Object.keys(labels).find((k) => plan.policy[k].includes(id))
        if (key) save({...plan.policy, [key]: plan.policy[key].filter((x) => x !== id)})
      }
    }
    panel.refreshPath = preview
    list()
    preview()
    showExit()
  }

  function tracePage(p) {
    p.innerHTML = `<div class="sc-section"><h3>选线预演</h3><small>仅根据已保存的策略、缓存和测速判断，不访问输入的地址。实际结果还取决于 DNS 和直连状态。</small></div>
 <form id="sc-trace" class="sc-flex">${inp('host', traceTarget, 'required placeholder="域名或 IP"')}${number('port', 443, 1, 65535)}${select('transport', { tcp: 'TCP', udp: 'UDP' }, 'tcp')}<button class="sc-btn sc-main" type="submit">预演</button></form><div id="sc-answer"></div>
 <div class="sc-wide sc-section sc-log-tools"><h3>最近记录</h3>
 <div class="sc-find"><label>${icon('search')}<input type="search" id="sc-log-search" aria-label="搜索连接记录" placeholder="搜索设备、站点、协议、端口或节点" value="${esc(logQuery)}"></label></div>
 ${btn('clear', '清空记录与记忆')}</div>
 <small>耗时从本次建连开始，计至收到首个响应或失败。一次访问可能有多次尝试。点击域名可预演访问路径。</small>
 <div id="sc-log"></div>`
    q('#sc-trace').onsubmit = async (e) => {
      e.preventDefault()
      const f = new FormData(e.target)
      traceTarget = f.get('host').trim()
      const box = q('#sc-answer')
      try {
        const a = await call(
          null,
          '?' +
            new URLSearchParams({
              host: traceTarget,
              port: f.get('port'),
              udp: f.get('transport') === 'udp' ? 1 : 0,
            }),
        )
        if (!box.isConnected) return
        box.innerHTML = `<div class="sc-review"><b>${a.exit ? '跟随 Tailscale 出口' : a.direct ? '仅直连' : a.cached ? '命中代理记忆' : data.preferences.mode === 'auto' ? '先直连，失败后尝试以下线路' : '使用以下代理'} · ${esc(a.choice.why)}</b><p>${
          a.direct || a.exit
            ? ''
            : (a.ids || [])
                .slice(0, 8)
                .map((id) => esc(nodes.get(id)?.name))
                .join(' → ') || '无可用线路'
        }</p><small>${esc(a.choice.rule || '默认策略')} ${a.choice.group ? ' · ' + esc(groupName(a.choice.group)) : ''}</small></div>`
      } catch (e) {
        box.textContent = e.message
      }
    }
    paintLog()
  }
  function logSource(e) {
    if (!e.site) return ''
    if (e.source === 'local') return '本机'
    if (e.source === 'tailscale') return 'Tailscale · ' + (e.device || '未识别设备')
    return '来源未知'
  }
  function paintLog(appended = null) {
    const query = logQuery.trim().toLowerCase()
    const panel = q('#sc-log')
    const stats = panel?.querySelector('.sc-stats')
    // Unfiltered rows already in the DOM stay focused when new events arrive.
    // Searches can lose matches on eviction, so evaluate the bounded history.
    const prepend = appended && !query && stats && panel.querySelector('.sc-entry')
    const events = prepend ? appended : data.events || []
    const rows = []
    for (let i = events.length - 1; i >= 0 && rows.length < 60; i--) {
      const e = events[i]
      const site = e.site || 'SmartClash'
      const source = logSource(e)
      const node = e.node ? nodes.get(e.node)?.name || '已移除的节点' : ''
      const protocol = [e.network?.toUpperCase(), e.port].filter(Boolean).join(' ')
      if (query && ![site, source, node, protocol, e.reason].some((v) => v?.toLowerCase().includes(query)))
        continue
      const at = e.atMs || e.at * 1000
      const time = at ? logClock.format(at) : '—'
      const ms = e.ms > 0 ? e.ms + ' ms' : e.site && e.ms === 0 ? '<1 ms' : ''
      const detail = [protocol, ms].filter(Boolean).join(' · ')
      rows.push(`<div class="sc-entry">
 <small class="sc-stamp"><time>${time}</time><span>${esc(detail)}</span></small>
 <div>${e.site && pathDomain(site) ? btn('log-path', site, '', 'sc-log-target', attr(site) + ' title="在访问路径中预演"') : '<b>' + esc(site) + '</b>'}<small class="${e.ok ? '' : 'sc-warn'}">${esc(e.reason)}</small></div>
 <div class="sc-path"><span>${esc(source)}</span><small>${esc(node)}</small></div>
</div>`)
    }
    if (prepend) {
      const counts = [data.direct, data.proxied, data.failed]
      stats.querySelectorAll('b').forEach((el, i) => { el.textContent = counts[i] })
      if (rows.length) {
        stats.insertAdjacentHTML('afterend', rows.join(''))
        while (panel.childElementCount > 61) panel.lastElementChild.remove()
      }
      return
    }
    panel.innerHTML =
      `<div class="sc-stats"><span>直连成功 <b>${data.direct}</b></span><span>代理成功 <b>${data.proxied}</b></span><span>失败尝试 <b>${data.failed}</b></span></div>` +
      (rows.join('') || no(query ? '没有符合条件的记录' : '尚无事件，实际连接记录只保留在内存中。'))
  }
  function settingsPage(el) {
    const p = data.preferences
    const row = (title, sub, control) =>
      `<label class="sc-wide sc-line"><span>${title}<small>${sub}</small></span>${control}</label>`
    el.innerHTML = `<form class="sc-settings"><div class="sc-section"><h3>本机代理</h3><small>地址只在这台机器生效。启动后，将应用的 HTTP 或 SOCKS5 代理指向下方端口。${solo ? '也可以在客户端托盘里启用系统代理。' : ''}</small></div>
 ${row('连接策略', 'SSH、内网和 Tailscale 目标保持直连', select('mode', modes, p.mode))}
 ${row('混合端口', '127.0.0.1 · HTTP / SOCKS5 / UDP', number('port', p.port, 1024, 65535))}
 ${row('直连超时', '毫秒，范围 300 至 15000', number('timeout', p.timeout, 300, 15000))}
 ${row('失败记忆', '分钟，到期后重新尝试直连', number('ttl', p.ttl, 1, 120))}
 ${toggle('sticky', '记住站点最近成功的节点 · 10 分钟', p.sticky)}
 ${typeof p.followExit === 'boolean' ? `<div class="sc-section"><h3>Tailscale 出口</h3><small id="sc-exit-status"></small></div>
 ${toggle('followExit', '直连优先时跟随已选的出口节点', p.followExit)}
 <div class="sc-exit-note">检测到出口后，本机公网连接交给系统路由。系统仅返回虚拟地址时，此请求会失败。无法确认出口时沿用原策略。强制代理和其他设备的转发流量保持原设置。</div>` : ''}
 <div class="sc-section"><h3>线路检查</h3></div>
 ${row('探测地址', '各目标分开记录，切回可查看近期结果', select('target', targets, p.target))}
 ${row('自动检查间隔', '秒，仅在运行中分批检查，低带宽模式至少 300 秒', number('interval', p.interval, p.lowBandwidth ? 300 : 15, 3600))}
 ${row('连续确认次数', '超限或恢复需要连续达到的次数', number('rounds', p.rounds, 1, 5))}
 ${toggle('refresh', '运行时每 6 小时自动更新远程订阅', p.refresh)}
 <div class="sc-section"><h3>本机直连地址解析</h3><small>只有系统返回虚拟地址时才尝试补查，不影响其他域名。</small></div>
 ${toggle('realDNS', '虚拟地址补查 · 仅这四个测试站点', p.realDNS)}
 <p class="sc-note">本机直连优先时，仅当系统只返回虚拟地址，才将 github.com、www.baidu.com、www.gstatic.com、registry-1.docker.io 中命中的域名发给阿里公共 DNS 加密解析。</p>
 <div class="sc-section"><h3>弱网省流</h3><small>空闲时暂停自动巡检，有业务才按需检查。手动测速不受影响。</small></div>
 ${toggle('lowBandwidth', '开启低带宽模式 · 每轮最多 2 个节点，单路检查', p.lowBandwidth)}
 <p class="sc-note">当前页每 15 秒更新，测速时每 3 秒更新，切到后台即暂停。空闲时也暂停自动更新订阅。</p>
 <div class="sc-wide sc-section">${btn('undo', '恢复上次配置', 'sync', '', data.rollback ? '' : 'disabled')}<button type="submit" class="sc-btn sc-main">保存设置</button></div></form>`
    el.querySelector('form').onsubmit = (e) => {
      e.preventDefault()
      const f = new FormData(e.target)
      const preferences = {}
      for (const [k, v] of Object.entries(p))
        preferences[k] = typeof v === 'boolean' ? f.has(k) : typeof v === 'number' ? +f.get(k) : f.get(k)
      action('settings', { preferences }, '设置已保存')
    }
  }
  function simulate() {
    dialog(
      '预演线路切换',
      `<p>模拟已确认的检测结果，不会连接实际订阅。拖动滑块或取消勾选，观察下一条连接会去哪里。</p>
 <div class="sc-review"><b>01　日美混合组</b><small>延迟上限 180 ms</small>
 ${[
   ['东京 01', 52],
   ['凤凰城 02', 143],
   ['新加坡 01', 69],
 ]
   .map(
     ([n, v], i) =>
       `${i === 2 ? '</div><div class="sc-review"><b>02　新加坡备用组</b><small>延迟上限 220 ms</small>' : ''}<label class="sc-sim"><input type="checkbox" checked><span>${n}</span><input type="range" min="20" max="320" value="${v}"><small></small></label>`,
   )
   .join('')}</div><div id="sc-out"></div>`,
      '完成',
      close,
    )
    const test = () => {
      const rows = Array.from(root.querySelectorAll('.sc-sim')).map((l, i) => {
        const t = +l.querySelector('[type=range]').value,
          up = l.querySelector('[type=checkbox]').checked
        l.querySelector('small').textContent = up ? t + ' ms' : '离线'
        return {
          title: l.querySelector('span').textContent,
          ms: t,
          ok: up && t <= (i === 2 ? 220 : 180),
        }
      })
      const n =
        rows
          .slice(0, 2)
          .filter((n) => n.ok)
          .sort((a, b) => a.ms - b.ms)[0] || (rows[2].ok ? rows[2] : null)
      q('#sc-out').innerHTML = n
        ? '<b>' + n.title + '</b> · ' + (n === rows[2] ? '首组无节点达标，使用备用组' : '留在首选组内')
        : '两组都没有达标节点'
    }
    q('.sc-body').oninput = test
    test()
  }
  function input(e) {
    const t = e.target
    if (t.closest('.sc-settings')) dirty = true
    if (t.id === 'sc-log-search') {
      logQuery = t.value
      paintLog()
    }
    if (t.id === 'sc-search') {
      limit = 60
      search = t.value
      paintNodes()
    }
    if (t.id === 'sc-finder') {
      editorCount = 80
      paintPicks()
    }
  }
  async function change(e) {
    const t = e.target
    if (t.name === 'sort') {
      sort = t.value
      paintNodes()
    }
    if (t.name === 'lowBandwidth' && t.closest('.sc-settings')) {
      const interval = q('.sc-settings [name="interval"]')
      if (interval) {
        interval.min = t.checked ? '300' : '15'
        if (!t.checked && +interval.value < 15) interval.value = '15'
        if (t.checked && +interval.value < 300) interval.value = '300'
      }
    }
    if (t.id === 'sc-file') {
      const f = t.files[0]
      if (!f) return
      if (f.size > 4194304) return error('文件不能超过 4 MiB')
      const field = q('textarea')
      field.value = await f.text()
    }
    if (!editor) return
    if (t.name === 'member') {
      const id = t.value
      editor.exclude = editor.exclude.filter((x) => x !== id)
      editor.include = editor.include.filter((x) => x !== id)
      editor[t.checked ? 'include' : 'exclude'].push(id)
      paintPicks()
    }
    if (t.name === 'auto') {
      if (!t.checked) {
        editor.include = chosenIds()
        editor.exclude = []
      }
      editor.auto = t.checked
      paintPicks()
    }
  }
  function nodeMenu(id) {
    const n = nodes.get(id),
      avoided = data.samples[id]?.avoid > now(),
      pinned = data.pinned === id
    dialog(
      n.name,
      `<small>${esc(sourceName(n.source))} · ${esc(n.type)} · ${n.udp ? '支持 UDP' : 'TCP'}</small>
 <p class="sc-probe-info">${esc(probeInfo(data.samples[id]))}</p>
 <p>临时优先只在本组生效，仍受健康检查和组优先级限制。暂避会在所有组里跳过此节点。</p>
 ${field('操作', select('operation', { pin: pinned ? '取消优先' : '组内临时优先', avoid: avoided ? '取消暂避' : '临时避开此节点', exclude: '从当前组排除' }, 'pin'))}
 ${field('时长', select('minutes', { 30: '30 分钟', 120: '2 小时', 1440: '24 小时' }, '30'))}`,
      '应用',
      (f) => {
        const op = f.get('operation')
        if (op === 'exclude') {
          let groups = data.groups.map((g) =>
            g.id === selected
              ? {
                  ...g,
                  include: (g.include || []).filter((n) => n !== id),
                  exclude: uniq([...(g.exclude || []), id]),
                }
              : g,
          )
          return action('groups', { groups }, '已排除节点')
        }
        return action(
          op,
          { id, minutes: (op === 'pin' ? pinned : avoided) ? 0 : +f.get('minutes') },
          '已更新节点偏好',
        )
      },
    )
  }
  function click(e) {
    const b = e.target.closest('[data-sc]')
    if (!b || busy || b.disabled) return
    const { sc, id, key } = b.dataset
    if (sc === 'unlock') return programs.access(() => show(root))
    if (sc === 'reload') {
      if (dirty) return toast('请先保存设置')
      return refresh()
    }
    if (sc === 'close') return cancel()
    if (sc === 'log-path') {
      pathTarget = id
      pathDevice = 'desk'
      return q('.sc-tabs [data-id=paths]').click()
    }
    if (sc === 'tab') {
      if (tab === id) return
      const go = () => {
        close()
        tab = id
        dirty = false
        render()
        refresh(true)
      }
      if (dirty) return ask('放弃未保存的设置？', '离开后将恢复原来的设置。', '放弃', go)
      return go()
    }
    if (sc === 'demo') return simulate()
    if (sc === 'copy')
      return navigator.clipboard
        ?.writeText('http://127.0.0.1:' + data.preferences.port)
        .then(() => toast('已复制代理地址'))
        .catch(() => toast('请手动复制本机代理地址'))
    if (sc === 'switch') {
      if (dirty) return toast('请先保存设置')
      if (!data.enabled && !nodes.size && data.preferences.mode !== 'direct') return importer()
      return ask(
        data.enabled ? '停止本机代理？' : '启动本机代理？',
        data.enabled
          ? '正在通过该代理的连接将断开，请先检查应用的代理设置。'
          : '将监听 127.0.0.1:' +
              data.preferences.port +
              '，仅处理应用交给此端口的流量。启用状态将在下次启动时恢复。',
        '确认',
        () => action('switch', { enable: !data.enabled }),
        data.enabled,
      )
    }
    if (sc === 'import') return importer()
    if (sc === 'group') {
      selected = id
      limit = 60
      search = ''
      paintRail()
      paintTable()
      return
    }
    if (sc === 'new' || sc === 'edit') return editorGroup(sc === 'new')
    if (sc === 'chip') {
      const l = editor[key],
        j = l.indexOf(id)
      if (j < 0) l.push(id)
      else l.splice(j, 1)
      b.classList.toggle('picked', j < 0)
      b.setAttribute('aria-pressed', j < 0)
      paintPicks()
      return
    }
    if (sc === 'reset') {
      editor.include = []
      editor.exclude = []
      paintPicks()
      return
    }
    if (sc === 'showPicks') {
      editorCount += 80
      paintPicks()
      return
    }
    if (sc === 'deleteGroup') {
      const g = editor.id
      if (data.rules.some((r) => r.groups.includes(g))) return error('请先移除引用该组的业务策略')
      return ask(
        '删除节点组？',
        '保留原始订阅和其他节点组。',
        '删除',
        () => action('groups', { groups: data.groups.filter((x) => x.id !== g) }, '节点组已删除'),
        true,
      )
    }
    if (sc === 'up' || sc === 'down') {
      const groups = data.groups.slice(),
        i = +id,
        j = i + (sc === 'up' ? -1 : 1)
      if (!groups[j]) return
      ;[groups[i], groups[j]] = [groups[j], groups[i]]
      return action('groups', { groups }, '已调整优先级')
    }
    if (sc === 'measure' || sc === 'single')
      return action(
        data.testing ? 'stopTest' : 'test',
        { id: id || active().id },
        data.testing ? '已取消检测' : '开始检测',
      )
    if (sc === 'more') {
      limit += 60
      paintNodes()
      return
    }
    if (sc === 'node') return nodeMenu(id)
    if (sc === 'update') return action('preview', { id })
    if (sc === 'rename')
      return dialog(
        '重命名来源',
        field('名称', inp('name', sourceName(id), 'required maxlength="48"')),
        '保存',
        (f) => action('rename', { id, name: f.get('name') }),
      )
    if (sc === 'source')
      return action('source', { id, enable: data.sources.find((x) => x.id === id).disabled })
    if (sc === 'remove')
      return ask(
        '移除 ' + sourceName(id) + '？',
        '将移除此来源、所属节点和上次配置备份。此操作无法撤销。',
        '移除',
        () => action('remove', { id }),
        true,
      )
    if (sc === 'rule') return editRule(id === undefined ? -1 : +id)
    if (sc === 'site') {
      q('dialog [name=site]').value = id
      return
    }
    if (sc === 'deleteRule')
      return ask('移除此策略？', '相应域名将回到默认组顺序。', '移除', () =>
        action('rules', { rules: data.rules.filter((_, i) => i !== +id) }),
      )
    if (sc === 'clear') return action('clear', {}, '已清空连接记录与站点记忆')
    if (sc === 'undo')
      return ask(
        '恢复上一份配置？',
        '将恢复上一版订阅、节点组和设置。代理的运行开关保持不变。',
        '恢复',
        () => action('undo', {}, '已恢复配置'),
      )
  }
  return { show, hide, refresh, bandwidthChanged: () => refresh(true) }
})()
if (document.getElementById('smartclash-root'))
  smartClashDesk.show(document.getElementById('smartclash-root'))
