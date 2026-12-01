/* Agent Console 화면. 데이터는 모두 백엔드 API(api/...) 결과만 표시 */
'use strict';

// ------------------------------------------------------------ 기본 도구
const $ = (s, r = document) => r.querySelector(s);
// 배열·null이 섞인 자식도 안전하게 교체(null·false는 제외)
function put(el, ...kids) { el.replaceChildren(...kids.flat(Infinity).filter(x => x != null && x !== false)); return el; }
function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k === 'style') e.style.cssText = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? '' : v);   // 내용은 항상 글자(text node)로만 넣음: HTML 문자열 삽입 경로 없음
  }
  for (const c of kids.flat(Infinity)) {
    if (c == null || c === false) continue;
    e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return e;
}
const svgNS = 'http://www.w3.org/2000/svg';
function s(tag, attrs, ...kids) {
  const e = document.createElementNS(svgNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) if (v != null) e.setAttribute(k, v);
  for (const c of kids.flat()) if (c != null) e.append(c instanceof Node ? c : document.createTextNode(String(c)));
  return e;
}

// ------------------------------------------------------------ 유휴 만료 · 세션 유지
const IDLE_EXPIRE_MS = 10 * 60 * 1000;   // 미입력 10분 경과 시 세션 만료
const POLL_IDLE_LIMIT_MS = 150 * 1000;   // 미입력 2분 30초 경과·백그라운드 탭에서는 자동 갱신 중단(서버 3분 쿠키 연장 차단)
const KEEPALIVE_MS = 190 * 1000;         // 입력 활동 중 3분 10초 경과 시 경량 요청으로 10분 쿠키 연장
const IDLE_KEY = 'wh_last_input_at';
let lastInputAt = Date.now();
let lastServerAt = Date.now();
let keepalivePending = false;
let sessionExpired = false;

function readLastInput() {
  try {
    const v = Number(localStorage.getItem(IDLE_KEY));
    if (Number.isFinite(v) && v > lastInputAt) lastInputAt = v;
  } catch { }
  return lastInputAt;
}

function expireSession(reason = '미입력 10분 경과 · 세션 만료') {
  if (sessionExpired) return;
  sessionExpired = true;
  if (typeof refreshTimer !== 'undefined') clearInterval(refreshTimer);
  try {
    const view = $('#view'); if (view) put(view, h('div', { class: 'empty' }, reason));
    const dp = $('.drawer-panel'); if (dp) put(dp);
    const mp = $('.modal-panel'); if (mp) put(mp);
    $('#drawer')?.classList.add('hidden');
    $('#modal')?.classList.add('hidden');
  } catch { }
  const isLocal = location.hostname === '127.0.0.1' || location.hostname === 'localhost';
  if (isLocal) return;
  const rd = encodeURIComponent(location.pathname + location.search + location.hash);
  location.replace('/oauth2/sign_out?rd=' + rd);
}

function checkIdle() {
  if (sessionExpired) return true;
  if (Date.now() - readLastInput() >= IDLE_EXPIRE_MS) { expireSession(); return true; }
  return false;
}

function canAutoPoll() {
  if (checkIdle()) return false;
  return !document.hidden && (Date.now() - readLastInput()) < POLL_IDLE_LIMIT_MS;
}

function noteUserInput() {
  if (checkIdle()) return;
  const now = Date.now();
  lastInputAt = now;
  try { localStorage.setItem(IDLE_KEY, String(now)); } catch { }
  if (!keepalivePending && (now - lastServerAt) >= KEEPALIVE_MS) {
    keepalivePending = true;
    api('me', { keep: true }).catch(() => { }).finally(() => { keepalivePending = false; });
  }
}

for (const ev of ['pointerdown', 'keydown', 'wheel', 'touchstart', 'input', 'change']) {
  window.addEventListener(ev, noteUserInput, { passive: true });
}
document.addEventListener('visibilitychange', () => { if (!document.hidden) checkIdle(); });
window.addEventListener('focus', checkIdle);
try { localStorage.setItem(IDLE_KEY, String(lastInputAt)); } catch { }
setInterval(checkIdle, 15000);

let ROUTE_SEQ = 0;   // 화면 이동 순번
async function api(path, opts = {}) {
  if (checkIdle()) return new Promise(() => { });
  const init = { method: opts.method || 'GET', headers: {}, redirect: 'manual' };
  if (opts.body !== undefined) { init.body = JSON.stringify(opts.body); init.headers['Content-Type'] = 'application/json'; }
  const seq = ROUTE_SEQ;
  let r, txt;
  try { r = await fetch((opts.base || 'api/') + path, init); }   // base: 다른 서비스 API(예: 'xfer/api/')
  catch { throw new Error('서버 연결 실패(네트워크 끊김 또는 로그인 만료)'); }
  if (r.type === 'opaqueredirect' || r.status === 401) {
    expireSession('세션 만료 · 로그인 이동');
    return new Promise(() => { });
  }
  try { txt = await r.text(); }
  catch { throw new Error('서버 응답 읽기 실패'); }
  // 조회 도중 다른 화면으로 이동한 경우: 늦게 도착한 응답이 현재 화면·주소를 덮지 않도록 여기서 멈춤(변경·전역 요청은 제외)
  if (init.method === 'GET' && !opts.keep && seq !== ROUTE_SEQ) return new Promise(() => { });
  let j, parsed = true;
  try { j = txt ? JSON.parse(txt) : {}; } catch { parsed = false; j = { error: txt }; }
  if (!r.ok) {
    let msg = typeof j.error === 'string' ? j.error : JSON.stringify(j.error ?? j);
    if (!parsed) msg = r.status === 401 || r.status === 403 ? '로그인 만료 · 새로 고침 필요' : '서버 응답 오류';
    throw new Error(`${r.status} ${clip(msg, 300)}`);
  }
  if (!parsed) throw new Error('응답 형식 오류(로그인 만료 가능) · 새로 고침 필요');
  lastServerAt = Date.now();
  return j;
}
// 버튼·필터에서 시작한 조회가 실패하면 조용히 멈추지 않고 알림 표시
window.addEventListener('unhandledrejection', e => { toast('오류: ' + (e.reason?.message || e.reason), true); });
// 주소 이동 없이 동작만 실행하는 링크
function act(label, fn, attrs = {}) { return h('a', { href: '#', role: 'button', ...attrs, onclick: e => { e.preventDefault(); fn(e); } }, label); }
function qs(o) {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== '' && v != null && v !== false) p.set(k, v);
  const t = p.toString();
  return t ? '?' + t : '';
}

function toast(msg, err) {
  const t = $('#toast');
  t.textContent = msg; t.className = 'toast' + (err ? ' err' : '');
  clearTimeout(toast._t); toast._t = setTimeout(() => t.classList.add('hidden'), err ? 6000 : 2500);
}

// ------------------------------------------------------------ 표시 형식
function parseT(v) {
  if (!v) return null;
  if (typeof v === 'string' && !/[zZ]|[+-]\d\d:?\d\d$/.test(v)) v += 'Z';  // DB 시각은 UTC
  const d = new Date(v);
  return isNaN(d) ? null : d;
}
let TZ = 'Asia/Seoul';   // 시작 시 백엔드 설정값(api/me의 tz)으로 교체
function fT(v, withDate = true) {
  const d = parseT(v); if (!d) return '-';
  const o = { timeZone: TZ, hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' };
  if (withDate) Object.assign(o, { month: '2-digit', day: '2-digit' });
  return d.toLocaleString('ko-KR', o);
}
function fAgo(v) {
  const d = parseT(v); if (!d) return '-';
  const s = (Date.now() - d) / 1000;
  if (s < 60) return `${Math.max(0, Math.floor(s))}초 전`;
  if (s < 3600) return `${Math.floor(s / 60)}분 전`;
  if (s < 86400) return `${Math.floor(s / 3600)}시간 전`;
  return `${Math.floor(s / 86400)}일 전`;
}
function fDur(a, b) {
  const x = parseT(a), y = parseT(b); if (!x || !y) return '-';
  return fSec((y - x) / 1000);
}
function fSec(sec) {
  if (sec == null || isNaN(sec)) return '-';
  sec = Number(sec);
  if (sec < 1) return `${Math.round(sec * 1000)}ms`;
  if (sec < 60) return `${sec.toFixed(1)}초`;
  if (sec < 3600) return `${Math.floor(sec / 60)}분 ${Math.round(sec % 60)}초`;
  return `${Math.floor(sec / 3600)}시간 ${Math.round((sec % 3600) / 60)}분`;
}
const nf = new Intl.NumberFormat('ko-KR');
const compactN = new Intl.NumberFormat('ko-KR', { notation: 'compact', maximumFractionDigits: 1 });  // 축 눈금용(예: 200만)
function fN(v) { return v == null ? '-' : nf.format(Math.round(Number(v))); }
function fUSD(v) {
  if (v == null) return '-';
  const n = Number(v);
  if (n === 0) return '$0';
  return '$' + (n < 0.01 ? n.toFixed(4) : n < 100 ? n.toFixed(2) : nf.format(Math.round(n)));
}
function fBytes(n) { if (n == null) return '-'; return n < 1024 ? `${n}B` : n < 1048576 ? `${(n / 1024).toFixed(1)}KB` : `${(n / 1048576).toFixed(1)}MB`; }
function short(v, n = 10) { if (!v) return '-'; v = String(v); return v.length > n ? v.slice(0, n) + '…' : v; }
function clip(v, n = 200) { if (v == null) return ''; v = String(v); return v.length > n ? v.slice(0, n) + '…' : v; }
function arr(v) { return (v || []).filter(x => x != null && x !== ''); }

const RISK = { high: ['critical', '위험 높음'], medium: ['serious', '위험 중간'], low: ['warn', '위험 낮음'] };
function riskTag(l) { return l ? h('span', { class: 'tag ' + RISK[l][0] }, RISK[l][1]) : null; }
function statusTag(st) {
  if (st === 'success') return h('span', { class: 'tag good' }, '성공');
  if (st === 'failure') return h('span', { class: 'tag critical' }, '실패');
  return h('span', { class: 'tag' }, st || '-');
}
function exitTag(c) {
  if (c.exit_code == null && c.is_error == null) {
    return c.output_at || c.output_preview != null || c.output != null ? h('span', { class: 'tag gray' }, '결과 있음') : h('span', { class: 'tag gray' }, '결과 없음');
  }
  if (c.is_error || (c.exit_code != null && c.exit_code !== 0)) return h('span', { class: 'tag critical' }, c.exit_code != null ? `종료 ${c.exit_code}` : '오류');
  return h('span', { class: 'tag good' }, c.exit_code != null ? `종료 ${c.exit_code}` : '정상');
}

// ------------------------------------------------------------ JSON 보기(원문)
function jsonView(value, opts = {}) {
  const wrap = h('div');
  let mode = 'tree';
  const text = () => JSON.stringify(value, null, 2);
  const body = h('div', { class: 'json' });
  const render = () => {
    put(body, mode === 'tree' ? jnode(value, null, 0, opts.openDepth ?? 2) : h('pre', { class: 'textmode' }, text()));
  };
  const size = new Blob([JSON.stringify(value) || '']).size;
  const tools = h('div', { class: 'json-tools' },
    h('div', { class: 'seg' },
      h('button', { class: 'on', onclick: e => { mode = 'tree'; segOn(e); render(); } }, '트리'),
      h('button', { onclick: e => { mode = 'text'; segOn(e); render(); } }, '텍스트')),
    h('button', { class: 'btn small', onclick: () => { navigator.clipboard.writeText(text()); toast('복사 완료'); } }, '복사'),
    h('button', { class: 'btn small', onclick: () => download((opts.name || 'raw') + '.json', text()) }, '내려받기'),
    h('button', { class: 'btn small', onclick: () => body.querySelectorAll('details').forEach(d => d.open = true) }, '모두 펼치기'),
    h('button', { class: 'btn small', onclick: () => body.querySelectorAll('details').forEach(d => d.open = false) }, '모두 접기'),
    h('span', { class: 'size' }, fBytes(size)));
  render();
  wrap.append(tools, body);
  return wrap;
}
function segOn(e) { [...e.target.parentNode.children].forEach(b => b.classList.toggle('on', b === e.target)); }
function download(name, text) {
  const a = h('a', { href: URL.createObjectURL(new Blob([text], { type: 'application/json' })), download: name });
  document.body.append(a); a.click(); a.remove();
}
function jprim(v) {
  if (v === null) return h('span', { class: 'z' }, 'null');
  if (typeof v === 'string') {
    if (v.length <= 400) return h('span', { class: 's' }, JSON.stringify(v));
    const sp = h('span', { class: 's' }, JSON.stringify(v.slice(0, 400)).slice(0, -1) + '…"');
    const more = h('span', { class: 'more', onclick: () => { sp.textContent = JSON.stringify(v); more.remove(); } }, `[전체 ${fN(v.length)}자 보기]`);
    return h('span', {}, sp, more);
  }
  if (typeof v === 'number') return h('span', { class: 'n' }, String(v));
  if (typeof v === 'boolean') return h('span', { class: 'b' }, String(v));
  return h('span', {}, String(v));
}
function jnode(v, key, depth, openDepth) {
  const label = key != null ? [h('span', { class: 'k' }, JSON.stringify(key)), ': '] : [];
  if (v && typeof v === 'object') {
    const isArr = Array.isArray(v);
    const entries = isArr ? v.map((x, i) => [i, x]) : Object.entries(v);
    const sum = isArr ? `[${entries.length}]` : `{${entries.length}}`;
    if (!entries.length) return h('div', { class: 'row' }, ...label, isArr ? '[]' : '{}');
    const d = h('details', depth < openDepth ? { open: true } : {});
    d.append(h('summary', {}, ...label, h('span', { class: 'z' }, sum)));
    let built = false;
    const build = () => { if (built) return; built = true; for (const [k, x] of entries) d.append(jnode(x, isArr ? null : k, depth + 1, openDepth)); };
    if (d.open) build(); else d.addEventListener('toggle', build, { once: true });
    return d;
  }
  return h('div', { class: 'row' }, ...label, jprim(v));
}

// ------------------------------------------------------------ 표·쪽 넘김·CSV
function table(cols, rows, { onRow, empty = '데이터 없음' } = {}) {
  if (!rows || !rows.length) return h('div', { class: 'empty' }, empty);
  const t = h('table', { class: 'tbl' },
    h('thead', {}, h('tr', {}, cols.map(c => h('th', { class: c.num ? 'num' : '' }, c.label)))),
    h('tbody', {}, rows.map(r => h('tr', { class: onRow ? 'click' : '', onclick: onRow ? (e) => { if (!e.target.closest('a,button,input')) onRow(r); } : null },
      cols.map(c => {
        const v = c.render ? c.render(r) : r[c.key];
        return h('td', { class: (c.num ? 'num ' : '') + (c.cls || '') }, v == null || v === '' ? '-' : v);
      })))));
  return h('div', { class: 'table-wrap' }, t);
}
// 쪽 넘기기: 전체 건수·현재 범위, 처음·이전·쪽 번호·다음·마지막, 한 쪽에 볼 개수 선택(바꾸면 첫 쪽으로)
const PAGE_SIZES = [20, 50, 100, 200];
function pager(total, st, reload) {
  const size = st.limit, pages = Math.max(1, Math.ceil(total / size)), cur = Math.floor(st.offset / size) + 1;
  const from = total ? st.offset + 1 : 0, to = Math.min(st.offset + size, total);
  const go = n => { st.offset = (Math.min(Math.max(n, 1), pages) - 1) * size; reload(); };
  const nums = [];
  for (let n = Math.max(1, cur - 2); n <= Math.min(pages, cur + 2); n++) nums.push(n);
  const btn = (label, n, opts = {}) => h('button', { class: 'btn small' + (opts.on ? ' on' : ''), disabled: opts.disabled, onclick: () => go(n) }, label);
  return h('div', { class: 'pager' },
    h('span', {}, `전체 ${fN(total)}건 · ${fN(from)}–${fN(to)}`),
    h('div', { class: 'btns' },
      btn('처음', 1, { disabled: cur <= 1 }), btn('이전', cur - 1, { disabled: cur <= 1 }),
      nums[0] > 1 ? h('span', { class: 'muted' }, '…') : null,
      nums.map(n => btn(String(n), n, { on: n === cur, disabled: n === cur })),
      nums[nums.length - 1] < pages ? h('span', { class: 'muted' }, '…') : null,
      btn('다음', cur + 1, { disabled: cur >= pages }), btn('마지막', pages, { disabled: cur >= pages })),
    h('label', {}, '보기', h('select', { onchange: e => { st.limit = Number(e.target.value); st.offset = 0; reload(); } },
      [...new Set([...PAGE_SIZES, size])].sort((a, b) => a - b).map(n => h('option', { value: n, selected: n === size }, `${n}건씩`)))));
}
function csvButton(name, cols, getRows) {
  return h('button', { class: 'btn', onclick: () => {
    const rows = getRows() || [];
    const esc = v => { v = v == null ? '' : typeof v === 'object' ? JSON.stringify(v) : String(v); return /[",\n]/.test(v) ? `"${v.replace(/"/g, '""')}"` : v; };
    const lines = [cols.map(c => esc(c[1])).join(','), ...rows.map(r => cols.map(c => esc(r[c[0]])).join(','))];
    const a = h('a', { href: URL.createObjectURL(new Blob(['﻿' + lines.join('\n')], { type: 'text/csv' })), download: name + '.csv' });
    document.body.append(a); a.click(); a.remove();
  } }, 'CSV 내보내기');
}

// ------------------------------------------------------------ 필터 부품
function sel(label, options, value, onchange, { all = '전체' } = {}) {
  const e = h('select', { onchange: ev => onchange(ev.target.value) },
    all != null ? h('option', { value: '' }, all) : null,
    options.map(o => { const [v, t] = Array.isArray(o) ? o : [o, o]; return h('option', { value: v, selected: String(v) === String(value ?? '') }, t); }));
  return label ? h('label', {}, label, e) : e;
}
const RANGES = [['1', '1시간'], ['24', '24시간'], ['168', '7일'], ['720', '30일'], ['2160', '90일']];
function rangeSel(value, onchange) { return sel('기간', RANGES, value, onchange, { all: null }); }
function search(value, ph, onsearch) {
  const i = h('input', { type: 'search', placeholder: ph, value: value || '' });
  i.addEventListener('keydown', e => { if (e.key === 'Enter') onsearch(i.value.trim()); });
  i.addEventListener('search', () => { if (!i.value) onsearch(''); });
  return i;
}
let FILTERS = null;
async function filtersData() { if (!FILTERS) FILTERS = await api('filters'); return FILTERS; }

// ------------------------------------------------------------ 서랍·모달
function openDrawer(title, tabs, { actions } = {}) {
  const d = $('#drawer'), p = $('.drawer-panel', d);
  const body = h('div', { class: 'drawer-body' });
  const bar = h('div', { class: 'tabs' });
  let cur = 0;
  const show = i => {
    cur = i; [...bar.children].forEach((b, j) => b.classList.toggle('on', j === i));
    put(body, bar);
    const c = tabs[i].render();
    if (c instanceof Promise) { const ph = h('div', { class: 'empty' }, '불러오는 중'); body.append(ph); c.then(x => ph.replaceWith(x)).catch(e => ph.replaceWith(h('div', { class: 'empty' }, '오류: ' + e.message))); }
    else body.append(c);
  };
  tabs.forEach((t, i) => bar.append(h('button', { onclick: () => show(i) }, t.label)));
  put(p, 
    h('div', { class: 'drawer-head' }, h('div', { class: 'drawer-title' }, title),
      h('div', { class: 'row-flex' }, actions || null, h('button', { class: 'btn', onclick: closeDrawer }, '닫기'))),
    body);
  d.classList.remove('hidden');
  show(0);
}
function closeDrawer() { $('#drawer').classList.add('hidden'); }
$('#drawer .drawer-mask').addEventListener('click', closeDrawer);
document.addEventListener('keydown', e => { if (e.key === 'Escape') { closeDrawer(); closeModal(); } });

function openModal(title, bodyEl, buttons) {
  const m = $('#modal');
  put($('.modal-panel', m), h('div', { class: 'modal-head' }, title), h('div', { class: 'modal-body' }, bodyEl),
    h('div', { class: 'modal-foot' }, buttons));
  m.classList.remove('hidden');
}
function closeModal() { $('#modal').classList.add('hidden'); }
$('#modal .modal-mask').addEventListener('click', closeModal);
function field(label, input, hint) { return h('label', { class: 'field' }, h('span', {}, label), input, hint ? h('span', { class: 'hint' }, hint) : null); }
function confirmBox(title, msg, okLabel, onOk, danger = true) {
  openModal(title, h('div', {}, msg), [h('button', { class: 'btn', onclick: closeModal }, '취소'),
    h('button', { class: 'btn ' + (danger ? 'danger' : 'primary'), onclick: async () => { closeModal(); await onOk(); } }, okLabel)]);
}
function kv(pairs) { return h('div', { class: 'kv' }, pairs.filter(Boolean).map(([k, v]) => [h('div', {}, k), h('div', {}, v == null || v === '' ? '-' : v)])); }

// ------------------------------------------------------------ 상세 서랍: 요청 / 도구 호출
function openRequest(rid) {
  let data;
  const load = async () => data || (data = await api('requests/' + encodeURIComponent(rid)));
  openDrawer('요청 ' + rid, [
    { label: '요약', render: async () => {
      const { row: r, tool_calls } = await load();
      const err = r.metadata?.error_information;
      return h('div', {},
        kv([['상태', statusTag(r.status)], ['시각', `${fT(r.startTime)} → ${fT(r.endTime)} (${fDur(r.startTime, r.endTime)})`],
          ['호출 유형', r.call_type], ['모델', `${r.model || '-'} (그룹 ${r.model_group || '-'}, 공급자 ${r.custom_llm_provider || '-'})`],
          ['에이전트(키 별칭)', r.metadata?.user_api_key_alias], ['키 해시', h('span', { class: 'mono' }, r.api_key)],
          ['세션', r.session_id ? h('a', { href: '#/sessions/' + encodeURIComponent(r.session_id), onclick: closeDrawer }, r.session_id) : null],
          ['토큰', `입력 ${fN(r.prompt_tokens)} · 출력 ${fN(r.completion_tokens)} · 합계 ${fN(r.total_tokens)}`],
          ['비용', fUSD(r.spend)], ['캐시', r.cache_hit === 'True' || r.cache_hit === true ? '적중' : '-'], ['요청 IP', r.requester_ip_address],
          ['User-Agent', r.metadata?.user_agent], ['API 기준 주소', r.api_base],
          err ? ['오류', h('pre', { style: 'margin:0;white-space:pre-wrap' }, `${err.error_class || ''} ${err.error_code || ''}\n${err.error_message || ''}`)] : null]),
        h('h4', {}, '이 요청의 도구 호출'),
        table([{ label: '확인 위치', render: c => c.origin === 'response' ? '응답(호출)' : '요청 이력' }, { label: '도구', key: 'tool_name' },
          { label: '명령', cls: 'cmd', key: 'command' }, { label: '결과', render: exitTag }, { label: '위험', render: c => riskTag(c.risk_level) }],
          tool_calls, { onRow: c => openToolCall(c.fmt, c.call_id) }));
    } },
    { label: '요청·응답', render: async () => { const { row: r } = await load(); return h('div', { class: 'split' },
      h('div', {}, h('h4', {}, '요청 (proxy_server_request)'), jsonView(r.proxy_server_request, { name: rid + '-request', openDepth: 1 })),
      h('div', {}, h('h4', {}, '응답 (response)'), jsonView(r.response, { name: rid + '-response', openDepth: 2 }))); } },
    { label: '메타데이터', render: async () => { const { row: r } = await load(); return jsonView(r.metadata, { name: rid + '-metadata', openDepth: 1 }); } },
    { label: '전체 원문', render: async () => { const { row: r } = await load(); return jsonView(r, { name: rid, openDepth: 1 }); } },
  ]);
}

function openToolCall(fmt, callId) {
  let data;
  const load = async () => data || (data = await api(`tool-calls/${encodeURIComponent(fmt)}/${encodeURIComponent(callId)}`));
  openDrawer(`도구 호출 ${callId}`, [
    { label: '요약', render: async () => {
      const { call: c, rules } = await load();
      let args = c.arguments_raw;
      try { args = JSON.stringify(JSON.parse(c.arguments_raw), null, 2); } catch { }
      return h('div', {},
        kv([['도구', h('span', {}, h('b', {}, c.tool_name), ' ', h('span', { class: 'tag' }, c.tool_type))], ['형식', c.fmt],
          ['호출 시각', fT(c.called_at)], ['결과 시각', c.output_at ? `${fT(c.output_at)} (다음 요청 기준 ${fDur(c.called_at, c.output_at)})` : '-'],
          ['결과', exitTag(c)], ['위험', rules.length ? h('div', {}, rules.map(r => h('div', {}, riskTag(r.severity), ' ', r.name, ' ', h('code', {}, r.pattern)))) : '-'],
          ['에이전트', c.key_alias], ['모델', c.model], ['실행 위치', c.workdir],
          ['세션', c.session_id ? h('a', { href: '#/sessions/' + encodeURIComponent(c.session_id), onclick: closeDrawer }, c.session_id) : null],
          ['호출 요청', act(c.request_id, () => openRequest(c.request_id))],
          ['결과 요청', c.output_request_id ? act(c.output_request_id, () => openRequest(c.output_request_id)) : '-'],
          ['확인 위치', c.origin === 'response' ? '모델 응답' : '다음 요청의 대화 이력(응답 원문 없음)'],
          c.truncated || c.output_truncated ? ['잘림', h('span', { class: 'tag warn' }, 'LiteLLM DB 저장 한도 초과로 일부 잘림')] : null]),
        h('h4', {}, '명령'), h('pre', { class: 'json' }, c.command || ''),
        h('h4', {}, '인자 원문'), h('pre', { class: 'json' }, args || ''),
        h('h4', {}, `실행 결과 ${c.output != null ? '(' + fN(c.output.length) + '자)' : ''}`),
        h('pre', { class: 'json', style: 'background:#111827;color:#e5e7eb' }, c.output ?? '결과 없음'));
    } },
    { label: '원문', render: async () => { const { raw } = await load(); return jsonView(raw, { name: 'toolcall-' + callId, openDepth: 4 }); } },
    { label: '색인 행', render: async () => { const { call } = await load(); return jsonView(call, { name: 'toolcall-row-' + callId }); } },
  ]);
}

// ------------------------------------------------------------ 차트(누적 막대)
const SERIES = ['var(--s1)', 'var(--s2)', 'var(--s3)', 'var(--s4)', 'var(--s5)', 'var(--s6)'];
const COLOR_MEMO = {};   // 묶음 종류(scope)별 이름 → 색
// 차트의 상위 6개 이름에 서로 다른 색 배정. 같은 종류(에이전트·분류·모델) 안에서는 전에 쓴 색을 우선 유지.
// (이전: 전체 화면이 색 6개를 공유해서, 다른 화면을 먼저 본 뒤에는 모든 계열이 회색으로 그려짐)
function assignColors(names, scope) {
  const memo = COLOR_MEMO[scope] || (COLOR_MEMO[scope] = {});
  const out = {}, taken = new Set();
  for (const n of names) if (memo[n] && !taken.has(memo[n])) { out[n] = memo[n]; taken.add(memo[n]); }
  for (const n of names) if (!out[n]) { const c = SERIES.find(x => !taken.has(x)); if (c) { out[n] = memo[n] = c; taken.add(c); } }
  return out;
}
function colorOf(name, scope = 'default') {
  if (name === '기타') return 'var(--s-other)';
  return (COLOR_MEMO[scope] || {})[name] || 'var(--s-other)';
}
function stackedBars(rows, { x = 't', g = 'g', y = 'n', bucket = 'hour', t0, t1, buckets: given, scope = 'default', fmtY = fN, height = 220 } = {}) {
  const totals = {};
  rows.forEach(r => totals[r[g]] = (totals[r[g]] || 0) + Number(r[y] || 0));
  const groups = Object.keys(totals).sort((a, b) => totals[b] - totals[a]);
  const keep = new Set(groups.slice(0, 6));
  const palette = assignColors(groups.slice(0, 6), scope);
  const colorOf = n => palette[n] || 'var(--s-other)';
  // 묶음(가로축 칸)은 백엔드가 정한 시작 시각 목록을 그대로 사용(일 단위 경계 = 서버 설정 시간대의 자정).
  // 목록이 없는 응답만 예전 방식(UTC 기준 계산)으로 그림
  const step = bucket === 'hour' ? 3600e3 : 86400e3;
  let fl = d => d;
  let buckets = (given || []).map(b => +parseT(b));
  if (!buckets.length) {
    const start = parseT(t0) || new Date(Math.min(...rows.map(r => parseT(r[x]))));
    const end = parseT(t1) || new Date();
    fl = d => bucket === 'hour' ? Math.floor(d / step) * step : (() => { const k = new Date(d); return Date.UTC(k.getUTCFullYear(), k.getUTCMonth(), k.getUTCDate()); })();
    for (let t = fl(+start); t <= +end; t += step) buckets.push(t);
    if (buckets.length > 400) buckets.splice(0, buckets.length - 400);
  }
  const idx = new Map(buckets.map((b, i) => [b, i]));
  const data = buckets.map(b => ({ t: b, parts: {} }));
  for (const r of rows) {
    const i = idx.get(fl(+parseT(r[x]))); if (i == null) continue;
    const name = keep.has(r[g]) ? r[g] : '기타';
    data[i].parts[name] = (data[i].parts[name] || 0) + Number(r[y] || 0);
  }
  const names = [...groups.slice(0, 6), ...(groups.length > 6 ? ['기타'] : [])];
  const maxV = Math.max(1, ...data.map(d => Object.values(d.parts).reduce((a, b) => a + b, 0)));
  const nice = niceMax(maxV);
  const W = 1000, H = height, L = 48, R = 8, T = 10, B = 24;
  const bw = (W - L - R) / Math.max(1, data.length);
  const yS = v => T + (H - T - B) * (1 - v / nice);
  const svg = s('svg', { viewBox: `0 0 ${W} ${H}`, preserveAspectRatio: 'none', height: H });
  const grid = s('g', { class: 'grid' }), axis = s('g', { class: 'axis' });
  for (let i = 0; i <= 4; i++) {
    const v = nice * i / 4, yy = yS(v);
    grid.append(s('line', { x1: L, x2: W - R, y1: yy, y2: yy }));
    axis.append(s('text', { x: L - 6, y: yy + 3, 'text-anchor': 'end' }, fmtY === fN ? compactN.format(v) : fmtY(v)));
  }
  const lblEvery = Math.ceil(data.length / 8);
  data.forEach((d, i) => {
    if (i % lblEvery === 0) {
      const dt = new Date(d.t);
      const lab = bucket === 'hour' ? dt.toLocaleString('ko-KR', { timeZone: TZ, hour: '2-digit', hour12: false, day: 'numeric' })
        : dt.toLocaleDateString('ko-KR', { timeZone: TZ, month: 'numeric', day: 'numeric' });
      axis.append(s('text', { x: L + bw * i + bw / 2, y: H - 6, 'text-anchor': 'middle' }, lab));
    }
  });
  svg.append(grid, axis);
  const bars = s('g');
  const gap = bw > 6 ? 2 : 0;
  data.forEach((d, i) => {
    let acc = 0;
    for (const n of names) {
      const v = d.parts[n]; if (!v) continue;
      const y0 = yS(acc), y1 = yS(acc + v);
      bars.append(s('rect', { x: L + bw * i + gap / 2, y: y1, width: Math.max(1, bw - gap), height: Math.max(0, y0 - y1 - (acc ? 1 : 0)), fill: colorOf(n) }));
      acc += v;
    }
  });
  svg.append(bars);
  const box = h('div', { class: 'chart' }, svg);
  const tip = h('div', { class: 'tip hidden' });
  const hl = s('rect', { y: T, height: H - T - B, width: bw, fill: 'rgba(17,24,39,.06)', visibility: 'hidden' });
  svg.insertBefore(hl, bars);
  svg.addEventListener('mousemove', e => {
    const rc = svg.getBoundingClientRect();
    const xv = (e.clientX - rc.left) / rc.width * W;
    const i = Math.floor((xv - L) / bw);
    if (i < 0 || i >= data.length) { tip.classList.add('hidden'); hl.setAttribute('visibility', 'hidden'); return; }
    const d = data[i];
    hl.setAttribute('x', L + bw * i); hl.setAttribute('visibility', 'visible');
    const dt = new Date(d.t);
    const title = bucket === 'hour' ? dt.toLocaleString('ko-KR', { timeZone: TZ, month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
      : dt.toLocaleDateString('ko-KR', { timeZone: TZ });
    const tot = Object.values(d.parts).reduce((a, b) => a + b, 0);
    put(tip, h('div', { class: 't' }, title, ' · 합계 ', fmtY(tot)),
      ...names.filter(n => d.parts[n]).map(n => h('div', { class: 'r' }, h('span', {}, h('span', { class: 'sw dot', style: `background:${colorOf(n)}` }), n), h('b', {}, fmtY(d.parts[n])))));
    tip.classList.remove('hidden');
    const px = e.clientX - box.getBoundingClientRect().left;
    tip.style.left = Math.min(px + 12, box.clientWidth - 200) + 'px'; tip.style.top = '8px';
  });
  svg.addEventListener('mouseleave', () => { tip.classList.add('hidden'); hl.setAttribute('visibility', 'hidden'); });
  box.append(tip);
  const legend = names.length > 1 ? h('div', { class: 'legend' }, names.map(n => h('span', {}, h('span', { class: 'sw', style: `background:${colorOf(n)}` }), n, ' ', h('span', { class: 'muted' }, fmtY(totals[n] ?? groups.slice(6).reduce((a, k) => a + totals[k], 0)))))) : null;
  if (!rows.length) return h('div', { class: 'empty' }, '기간 내 데이터 없음');
  return h('div', {}, box, legend);
}
function niceMax(v) {
  // 눈금 4칸이 깔끔한 값(1·2·5 계열)으로 떨어지도록 최댓값 결정
  const raw = v / 4, p = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = [1, 2, 2.5, 5, 10].map(m => m * p).find(x => x >= raw);
  return step * 4;
}

// ------------------------------------------------------------ 메뉴
const ICON = {
  home: 'M3 10.5 12 3l9 7.5V21h-6v-6H9v6H3z', sessions: 'M4 5h16v4H4zM4 11h16v4H4zM4 17h10v3H4z',
  tools: 'M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z',
  requests: 'M4 4h16v16H4zM8 8h8M8 12h8M8 16h5', errors: 'M12 3 2 21h20zM12 10v5M12 18v.5',
  risk: 'M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z', keys: 'M15 3a6 6 0 1 0 0 12 6 6 0 0 0 0-12zM9.5 13.5 3 20v1h3l1-1v-2h2v-2h2',
  teams: 'M8 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM16 11a3 3 0 1 0 0-6M2 20c0-3.5 2.7-6 6-6s6 2.5 6 6M15 14c3.3 0 7 2.5 7 6',
  users: 'M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM4 21c0-4 3.6-7 8-7s8 3 8 7', models: 'M12 2 3 7v10l9 5 9-5V7zM3 7l9 5 9-5M12 12v10',
  usage: 'M4 20V10M10 20V4M16 20v-7M22 20H2', 'model-usage': 'M4 20V10M10 20V4M16 20v-7M22 20H2',
  activity: 'M3 6h12M3 12h8M3 18h16M19 4v4M15 10v4',
  orchestration: 'M3 5h5v5H3zM16 4h5v4h-5zM16 10h5v4h-5zM16 16h5v4h-5zM8 7.5h4M12 6v12M12 6h4M12 12h4M12 18h4',
  agents: 'M12 5a2 2 0 1 0 0 .1M5 19a2 2 0 1 0 0 .1M19 19a2 2 0 1 0 0 .1M12 7v4M12 11l-6 6M12 11l6 6',
  installs: 'M12 3v12M7 10l5 5 5-5M4 20h16', sources: 'M4 4h16v6H4zM4 14h16v6H4zM8 7h.01M8 17h.01',
  acp: 'M3 6h7v12H3zM14 6h7v12h-7zM10 10h4M10 14h4',
  fallbacks: 'M5 4v6a4 4 0 0 0 4 4h10M15 10l4 4-4 4M5 4h.01', audit: 'M6 3h9l4 4v14H6zM9 12h7M9 16h7M9 8h3', system: 'M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1 7 17M17 7l2.1-2.1',
  aliases: 'M3 7h11l7 5-7 5H3zM8 12h.01',
  files: 'M3 5h7l2 2h9v13H3zM9 14l3-3 3 3M12 11v6',
};
const MENU = [
  ['', [['home', '홈']]],
  ['에이전트 활동', [['orchestration', '오케스트레이션'], ['a2a', 'A2A 작업'], ['activity', '도구 호출 분석'], ['agents', '에이전트 호출'], ['acp', 'ACP 세션'], ['installs', '설치·다운로드'], ['sessions', '세션'], ['tools', '도구 호출 목록']]],
  ['게이트웨이', [['aliases', '모델 별칭'], ['model-usage', '모델 사용량'], ['sources', '모델 출처'], ['fallbacks', '폴백 구조'], ['keys', '키 관리']]],
];
// 화면 안 보조 아이콘(메뉴 아이콘과 같은 24칸·1.7 선·각진 끝)
Object.assign(ICON, {
  'i-live': 'M2 12h4l3-7 5 14 3-7h5',
  'i-ok': 'M4 4h16v16H4zM8 12.5l2.8 2.8L16.5 9',
  'i-fail': 'M4 4h16v16H4zM9 9l6 6M15 9l-6 6',
  'i-to': 'M3 12h16M14 7l5 5-5 5',
  'i-run': 'M12 3a9 9 0 1 0 9 9',
  'i-req': 'M3 5h12v5M3 5v14h18v-6M14 13l7-7M15 6h6v6',
  'i-rep': 'M21 5H9v5M21 5v14H3v-6M10 13l-7-7M9 6H3v6',
  'i-tool': 'M14.7 6.3a4 4 0 0 0-5.4 5.4L3 18l3 3 6.3-6.3a4 4 0 0 0 5.4-5.4l-2.6 2.6-2.4-.6-.6-2.4z',
  'i-fallback': 'M4 4v7h12M12 7l4 4-4 4M20 4v16',
  'i-json': 'M8 4H6a2 2 0 0 0-2 2v4a2 2 0 0 1-2 2 2 2 0 0 1 2 2v4a2 2 0 0 0 2 2h2M16 4h2a2 2 0 0 1 2 2v4a2 2 0 0 0 2 2 2 2 0 0 0-2 2v4a2 2 0 0 1-2 2h-2',
  'i-embed': 'M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6zM10 7h4M7 10v4M17 10v4M10 17h4',
  'i-rest': 'M4 6h16M4 12h10M4 18h14M18 10l3 2-3 2',
  'i-ip-local': 'M3 4h18v12H3zM8 20h8M12 16v4M7 9l2 2-2 2M11 13h4',
  'i-ip-vpn': 'M12 3l7 3v5c0 4.5-3 7.8-7 9-4-1.2-7-4.5-7-9V6zM9 12l2 2 4-4',
  'i-ip-lan': 'M12 4a2 2 0 1 0 0 .1M5 19a2 2 0 1 0 0 .1M19 19a2 2 0 1 0 0 .1M12 6v6M12 12H5v5M12 12h7v5',
  'i-ip-pub': 'M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zM2 12h20M12 2a15 15 0 0 1 0 20M12 2a15 15 0 0 0 0 20',
  'i-ip-none': 'M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20zM8 12h8',
  a2a: 'M3 7h4v4H3zM17 13h4v4h-4zM7 9h6v6H7zM13 15l4 0M7 9L4 9',
});
function icon(name, cls) { return s('svg', { class: cls, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': 1.7, 'stroke-linecap': 'square', 'stroke-linejoin': 'miter', 'aria-hidden': 'true' }, s('path', { d: ICON[name] })); }
function renderNav(active) {
  put($('#nav'), ...MENU.flatMap(([g, items]) => [g ? h('div', { class: 'nav-group' }, g) : null,
    ...items.map(([id, label]) => h('a', { class: 'nav-item' + (active === id || (ALIAS[active] === id) ? ' active' : ''), href: '#/' + id }, icon(id), label))]));
}
const ALIAS = { teams: 'keys', users: 'keys', models: 'aliases', usage: 'model-usage' };

// ------------------------------------------------------------ 라우터
const ROUTES = {};
let ME = { admin: false };
let refreshTimer = null;
function pageHead(title, sub, right) {
  return h('div', { class: 'page-head' }, h('div', {}, h('h1', { class: 'page-title' }, title), sub ? h('div', { class: 'page-sub' }, sub) : null),
    h('div', { class: 'row-flex' }, right || null));
}
function hashState() {
  const [path, query] = location.hash.replace(/^#\/?/, '').split('?');
  return { parts: path.split('/').map(decodeURIComponent), params: Object.fromEntries(new URLSearchParams(query || '')) };
}
function setParams(params) {
  const { parts } = hashState();
  const q = new URLSearchParams(Object.entries(params).filter(([, v]) => v !== '' && v != null && v !== false)).toString();
  history.replaceState(null, '', '#/' + parts.map(encodeURIComponent).join('/') + (q ? '?' + q : ''));
}
async function route() {
  clearInterval(refreshTimer);
  const seq = ++ROUTE_SEQ;   // 이전 화면이 보낸 조회는 api()에서 폐기
  closeDrawer(); closeModal(); if (typeof closeGroupedPicker === 'function') closeGroupedPicker();   // 뒤로 가기 등으로 화면이 바뀌면 이전 화면의 서랍·창·팝오버는 닫음
  const { parts, params } = hashState();
  const id = parts[0] || 'home';
  renderNav(id);
  const view = $('#view');
  put(view, h('div', { class: 'empty' }, '불러오는 중'));
  try { await (ROUTES[id] || ROUTES.home)(view, parts.slice(1), params); }
  catch (e) { if (seq === ROUTE_SEQ) put(view, h('div', { class: 'card' }, h('div', { class: 'card-body' }, '오류: ' + e.message))); console.error(e); }
}
window.addEventListener('hashchange', route);

// ------------------------------------------------------------ 실시간 호출(홈·폴백 구조 공용)
// 요청 한 건 = 한 줄. 새 요청은 맨 위에 한 줄씩 쌓임(기존 줄은 그대로 두고 새 줄만 추가)
// 로고: LiteLLM 관리 화면 내장 로고 + 제공사별 SVG(orcarouter·zai·thinkingmachines·xai·kimi·minimax·meta·mistral·xiaomi·kling·baai)
const MODEL_LOGO = [
  [/anthropic|claude/i, 'anthropic.svg', 'Anthropic'],
  [/deepseek/i, 'deepseek.svg', 'DeepSeek'],
  [/qwen/i, 'qwen.png', 'Qwen'],
  [/glm|z-ai|zai/i, 'zai.svg', 'Z.ai GLM'],
  [/thinkingmachines|inkling/i, 'thinkingmachines.svg', 'Thinking Machines'],
  [/grok|x-ai|xai/i, 'xai.svg', 'xAI'],
  [/kimi|moonshot/i, 'kimi.svg', 'Moonshot Kimi'],
  [/minimax/i, 'minimax.svg', 'MiniMax'],
  [/meta|llama/i, 'meta.svg', 'Meta'],
  [/mistral|mixtral|codestral/i, 'mistral.svg', 'Mistral'],
  [/xiaomi|mimo/i, 'xiaomi.svg', 'Xiaomi'],
  [/kling/i, 'kling.svg', 'Kling'],
  [/bge|baai/i, 'baai.svg', 'BAAI'],
  [/orcarouter|^orca(?:\b|[-/])/i, 'orcarouter.png', 'OrcaRouter'],
  [/auto_router|^auto$/i, 'litellm_monogram.svg', 'LiteLLM 자동 라우터'],
  [/hy\d|tencent|hunyuan/i, 'tencent.svg', 'Tencent'],
  [/gemini|gemma|lyria|nano-banana|google/i, 'google.svg', 'Google'],
  [/(?:^|\/)openai\/|gpt|(?:^|\/)o\d/i, 'openai_small.svg', 'OpenAI'],
];
const AGENT_LOGO = [[/claude/i, 'anthropic.svg', 'Claude Code'], [/codex/i, 'openai_small.svg', 'Codex'], [/hermes/i, 'hermes.png', 'Hermes'],
  [/opencode/i, 'opencode.svg', 'OpenCode'], [/agy|antigravity|gemini/i, 'google.svg', 'Antigravity']];
function cleanModel(raw) {
  if (!raw) return '';
  const s = String(raw).trim();
  // LiteLLM OpenAI-호환 라우팅 접두어(openai/<provider>/<slug>)와 hosted_vllm/·openrouter/ 제거
  if (/^openai\/[^/]+\/.+/i.test(s)) return s.slice(7);
  if (/^(?:hosted_vllm|openrouter)\//i.test(s)) return s.replace(/^(?:hosted_vllm|openrouter)\//i, '');
  return s;
}
function logo(name, table, fallbackIcon) {
  const c = table === MODEL_LOGO ? cleanModel(name) : name;
  const hit = c && table.find(([re]) => re.test(c));
  return hit ? h('img', { class: 'lg', src: 'static/logos/' + hit[1], alt: '', title: hit[2] }) : icon(fallbackIcon, 'ic lg');
}
function modelLogo(rawModel, fallbackName) {
  const c1 = cleanModel(rawModel);
  const hit1 = c1 && MODEL_LOGO.find(([re]) => re.test(c1));
  if (hit1) return h('img', { class: 'lg', src: 'static/logos/' + hit1[1], alt: '', title: hit1[2] });
  const c2 = cleanModel(fallbackName);
  const hit2 = c2 && MODEL_LOGO.find(([re]) => re.test(c2));
  if (hit2) return h('img', { class: 'lg', src: 'static/logos/' + hit2[1], alt: '', title: hit2[2] });
  return icon('models', 'ic lg');
}
function modelBadge(alias, rawModel) {
  const raw = cleanModel(rawModel);
  const showRaw = raw && raw !== alias;
  const tip = rawModel && rawModel !== alias ? `${alias || raw} (${rawModel})` : (alias || raw);
  return h('span', { class: 'lf-m', title: tip },
    modelLogo(rawModel, alias),
    h('b', {}, alias || raw),
    showRaw ? h('span', { class: 'lf-raw' }, raw) : null);
}
const API_FORMAT_META = {
  openai_chat:      { label: 'OpenAI Chat',  logo: 'openai_small.svg', ep: '/v1/chat/completions', tone: 'openai' },
  openai_responses: { label: 'OpenAI Resp',  logo: 'openai_small.svg', ep: '/v1/responses',        tone: 'openai-resp' },
  anthropic:        { label: 'Anthropic',    logo: 'anthropic.svg',    ep: '/v1/messages',         tone: 'anthropic' },
  gemini:           { label: 'Gemini',       logo: 'google.svg',       ep: 'generateContent',      tone: 'gemini' },
  embedding:        { label: 'Embedding',    icon: 'i-embed',          ep: '/v1/embeddings',       tone: 'embed' },
  models:           { label: 'Models',       icon: 'i-rest',           ep: '/v1/models',           tone: 'rest' },
  other:            { label: 'JSON API',     icon: 'i-json',           ep: 'JSON',                 tone: 'other' },
};
function inferApiFormat(apiFormat, callType) {
  if (apiFormat && API_FORMAT_META[apiFormat]) return apiFormat;
  const ct = String(callType || '').toLowerCase();
  if (ct.includes('responses')) return 'openai_responses';
  if (ct.includes('anthropic') || ct.includes('/messages')) return 'anthropic';
  if (ct.includes('gemini') || ct.includes('generate_content') || ct.includes('generatecontent')) return 'gemini';
  if (ct.includes('embedding')) return 'embedding';
  if (ct.includes('/models') || ct === '/model/info' || ct === 'models') return 'models';
  if (ct === 'acompletion' || ct === 'completion' || ct.includes('chat/completions')) return 'openai_chat';
  return 'other';
}
function apiFormatBadge(apiFormat, payloadShape, callType) {
  const key = inferApiFormat(apiFormat, callType);
  const meta = API_FORMAT_META[key] || API_FORMAT_META.other;
  const shape = payloadShape || (key === 'models' ? 'GET' : 'JSON');
  const mark = meta.logo
    ? h('img', { class: 'lg', src: 'static/logos/' + meta.logo, alt: '', title: meta.label })
    : icon(meta.icon || 'i-json', 'ic lg lf-api-ic ' + meta.tone);
  const tip = `${meta.label} (${meta.ep}) · 요청 형태: ${shape}` + (callType ? ` · call_type: ${callType}` : '');
  return h('span', { class: 'lf-api ' + meta.tone, title: tip },
    mark,
    h('b', { class: 'lf-api-lbl' }, meta.label),
    h('span', { class: 'lf-fmt-chip' + (shape.includes('Schema') || shape.includes('Object') ? ' structured' : '') }, shape));
}
function classifyIp(ip) {
  const v = String(ip || '').trim();
  if (!v) return { tone: 'none', icon: 'i-ip-none', desc: '미기록' };
  if (v === '127.0.0.1' || v === '::1' || v === 'localhost' || v.startsWith('127.')) {
    return { tone: 'local', icon: 'i-ip-local', desc: '로컬' };
  }
  const m = /^100\.(\d{1,3})\./.exec(v);
  if (m && Number(m[1]) >= 64 && Number(m[1]) <= 127) {
    return { tone: 'vpn', icon: 'i-ip-vpn', desc: 'Tailscale VPN' };
  }
  if (/^(10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(v) || v.startsWith('fc') || v.startsWith('fd')) {
    return { tone: 'lan', icon: 'i-ip-lan', desc: '내부망' };
  }
  return { tone: 'pub', icon: 'i-ip-pub', desc: '외부망' };
}
function ipBadge(ip, alias) {
  const v = String(ip || '').trim();
  const c = classifyIp(v);
  const tip = (v ? `호출 IP: ${v} (${c.desc})` : '호출 IP 미기록') + (alias ? ` · 키: ${alias}` : '');
  return h('span', { class: 'lf-ip ' + c.tone, title: tip },
    icon(c.icon, 'ic lf-ip-ic'),
    h('span', { class: 'lf-ip-txt' }, v || '-'));
}
function makeLive({ fb = false, onFilter } = {}) {
  const MAX = 60;
  const live = { fb, ids: null, body: h('div', { class: 'lf-body' }), stamp: h('span', { class: 'note' }) };
  live.el = h('div', { class: 'lf' },
    h('div', { class: 'lf-row lf-headrow' }, ['시각', '', 'API 형태', '호출 IP', '모델 경로', '폴백', '소요', '토큰', '비용'].map((x, i) => h('span', { class: i >= 6 ? 'num' : '' }, x))),
    live.body);
  const row = (r, fresh) => {
    const fail = r.status === 'failure', fbk = r.fallbacks > 0;
    const hasSwitch = r.model_group && r.origin && r.model_group !== r.origin;
    const primaryAlias = r.origin || r.model_group || '';
    return h('div', { class: 'lf-row' + (fail ? ' fail' : '') + (fresh ? ' fresh' : ''), 'data-id': r.request_id, title: fail && r.error ? r.error : r.request_id, onclick: () => openRequest(r.request_id) },
      h('span', { class: 'lf-time' }, fT(r.startTime, false)),
      h('span', { class: 'lf-st ' + (fail ? 'fail' : 'ok'), title: fail ? '실패' : '성공' }, icon(fail ? 'i-fail' : 'i-ok', 'ic')),
      h('span', { class: 'lf-api-cell' }, apiFormatBadge(r.api_format, r.payload_shape, r.call_type)),
      h('span', { class: 'lf-ip-cell' }, ipBadge(r.requester_ip, r.alias)),
      h('span', { class: 'lf-route' },
        hasSwitch
          ? [modelBadge(r.origin, null), icon('i-to', 'ic lf-to'), modelBadge(r.model_group, r.model)]
          : (primaryAlias || r.model ? modelBadge(primaryAlias, r.model) : h('span', { class: 'muted' }, '모델 미지정')),
        fail && r.error ? h('span', { class: 'lf-err' }, clip(r.error, 90)) : null),
      h('span', {}, fbk ? h('span', { class: 'lf-fb' }, icon('i-fallback', 'ic'), `${fN(r.fallbacks)}회`) : h('span', { class: 'muted' }, '-')),
      h('span', { class: 'num' }, fSec(r.duration_ms != null ? r.duration_ms / 1000 : null)),
      h('span', { class: 'num' }, fN(r.total_tokens)),
      h('span', { class: 'num' }, fUSD(r.spend)));
  };
  live.refresh = async () => {
    const res = await api('fallbacks/live' + qs({ minutes: 60, limit: MAX, only_fallback: live.fb ? 'true' : '' }));
    const first = live.ids == null;
    if (first) { live.ids = new Set(); put(live.body); }
    const fresh = res.rows.filter(r => !live.ids.has(r.request_id));          // 최신순
    for (const r of fresh.reverse()) { live.ids.add(r.request_id); live.body.prepend(row(r, !first)); }   // 오래된 것부터 맨 위에 쌓기
    while (live.body.children.length > MAX) { live.ids.delete(live.body.lastElementChild.dataset.id); live.body.lastElementChild.remove(); }
    if (!live.body.children.length) put(live.body, h('div', { class: 'empty' }, live.fb ? '최근 60분 폴백 발생 없음' : '최근 60분 호출 없음'));
    else live.body.querySelector(':scope > .empty')?.remove();
    put(live.stamp, `최근 60분 · 최대 ${MAX}건 · 갱신 ${fT(res.server_now, false)}`);
  };
  live.card = (...extra) => card(h('span', { class: 'lv-title' }, icon('i-live', 'ic'), '실시간 호출'), live.el,
    h('div', { class: 'row-flex' }, live.stamp,
      h('div', { class: 'seg' }, [[false, '전체'], [true, '폴백 발생만']].map(([v, tx]) =>
        h('button', { class: live.fb === v ? 'on' : '', onclick: e => { live.fb = v; segOn(e); live.ids = null; onFilter && onFilter(); live.refresh().catch(err => toast(err.message, true)); } }, tx))),
      ...extra), true);
  return live;
}

// ------------------------------------------------------------ 홈
ROUTES.home = async (view, _, params) => {
  const st = { hours: params.hours || '24', auto: params.auto !== '0' };
  const live = makeLive({ fb: params.fb === '1', onFilter: () => setParams({ ...st, auto: st.auto ? '' : '0', fb: live.fb ? '1' : '' }) });
  const draw = async () => {
    const [d] = await Promise.all([api('overview' + qs({ hours: st.hours })), live.refresh()]);
    const k = d.kpi;
    const rate = k.success_rate != null ? Number(k.success_rate).toFixed(1) + '%' : '-';
    const ix = d.indexer || {};
    put(view, 
      pageHead('홈', h('span', {}, `최근 ${RANGES.find(r => r[0] === st.hours)?.[1] || st.hours + '시간'} · 색인 ${fAgo(ix.last_run_at)} `,
        ix.last_error ? h('a', { class: 'tag critical', href: '#/system' }, '색인 오류') : ix.stale ? h('a', { class: 'tag warn', href: '#/system' }, '색인 지연') : null), [
        rangeSel(st.hours, v => { st.hours = v; setParams({ ...st, auto: st.auto ? '' : '0', fb: live.fb ? '1' : '' }); draw(); }),
        h('label', {}, h('input', { type: 'checkbox', checked: st.auto, onchange: e => { st.auto = e.target.checked; setParams({ ...st, auto: st.auto ? '' : '0', fb: live.fb ? '1' : '' }); arm(); } }), '10초 자동 갱신'),
        h('button', { class: 'btn', onclick: draw }, '새로 고침')]),
      h('div', { class: 'kpis' },
        kpi('요청', fN(k.requests), `실패 ${fN(k.failures)}`), kpi('성공률', rate),
        kpi('비용', fUSD(k.spend)), kpi('토큰', fN(k.tokens)),
        kpi('진행 중 세션', fN(k.active_sessions), '최근 10분 내 요청'), kpi('세션', fN(k.sessions)),
        kpi('도구 호출', fN(k.tool_calls), h('a', { href: '#/activity' }, '분석')), kpi('에이전트 호출', fN(k.agent_calls), h('a', { href: '#/agents' }, '내역')),
        kpi('설치·다운로드', fN(k.installs), h('a', { href: '#/installs' }, '내역')), kpi('폴백 발생', fN(k.fallbacks), h('a', { href: '#/fallbacks' }, '구조')),
        kpi('위험 감지', fN(k.risky), h('a', { href: '#/risk' }, '감지 내역'))),
      live.card(h('a', { href: '#/fallbacks' }, '폴백 구조')),
      card('에이전트별 요청 추이', stackedBars(d.series, { bucket: d.bucket, buckets: d.buckets, t0: d.t0, t1: d.t1, scope: 'alias' }), h('span', { class: 'note' }, '에이전트 = LiteLLM 키 별칭')),
      h('div', { class: 'grid2' },
        card('최근 도구 호출', table([
          { label: '시각', cls: 'nowrap', render: r => fT(r.called_at) }, { label: '에이전트', key: 'key_alias' },
          { label: '도구', key: 'tool_name' }, { label: '명령', cls: 'cmd', render: r => clip(r.command, 160) },
          { label: '결과', render: exitTag }, { label: '위험', render: r => riskTag(r.risk_level) }],
          d.recent_tools, { onRow: r => openToolCall(r.fmt, r.call_id) }), h('a', { href: '#/tools' }, '전체 보기'), true),
        card('최근 오류', table([
          { label: '시각', cls: 'nowrap', render: r => fT(r.startTime) },
          { label: 'API 형태', cls: 'nowrap', render: r => apiFormatBadge(r.api_format, null, r.call_type) },
          { label: '호출 IP', cls: 'nowrap', render: r => ipBadge(r.requester_ip, r.alias) },
          { label: '모델', render: r => (r.model_group || r.model) ? modelBadge(r.model_group || '', r.model) : '-' },
          { label: '오류', render: r => clip(r.error, 140) }], d.recent_errors, { onRow: r => openRequest(r.request_id), empty: '오류 없음' }),
          h('a', { href: '#/errors' }, '전체 보기'), true)),
      h('div', { class: 'grid2', style: 'margin-top:16px' },
        card('키 예산 사용', table([
          { label: '키', render: r => r.key_alias || short(r.token, 12) },
          { label: '사용', num: true, render: r => fUSD(r.spend) }, { label: '예산', num: true, render: r => r.max_budget ? fUSD(r.max_budget) : '없음' },
          { label: '사용률', render: r => meter(r.spend, r.max_budget) }, { label: '주기', key: 'budget_duration' },
          { label: '상태', render: r => r.blocked ? h('span', { class: 'tag critical' }, '차단') : h('span', { class: 'tag good' }, '사용') }],
          d.budgets, { onRow: r => openKey(r.token) }), h('a', { href: '#/keys' }, '키 관리'), true),
        card('모델별 응답 시간', table([
          { label: '모델', render: r => {
            const raw = cleanModel(r.model);
            const aliases = (r.aliases || []).filter(a => a && a !== raw && a !== r.model && !raw.endsWith('/' + a));
            return h('span', { class: 'lf-m', title: r.model || '' },
              modelLogo(r.model, aliases[0]),
              h('b', {}, raw || r.model),
              aliases.length ? h('span', { class: 'lf-alias' }, aliases.join(', ')) : null);
          } }, { label: '요청', num: true, render: r => fN(r.n) }, { label: '실패', num: true, render: r => fN(r.fail) },
          { label: '중앙값', num: true, render: r => fSec(r.p50) }, { label: '95%', num: true, render: r => fSec(r.p95) }],
          d.latency), null, true)));
  };
  const arm = () => { clearInterval(refreshTimer); if (st.auto) refreshTimer = setInterval(() => { if (canAutoPoll() && $('#drawer').classList.contains('hidden')) draw().catch(() => { }); }, 10000); };
  await draw(); arm();
};
function kpi(label, value, sub) { return h('div', { class: 'kpi' }, h('div', { class: 'kpi-label' }, label), h('div', { class: 'kpi-value' }, value), sub ? h('div', { class: 'kpi-sub' }, sub) : null); }
function card(title, body, right, flush) {
  return h('div', { class: 'card' }, h('div', { class: 'card-head' }, h('div', { class: 'card-title' }, title), right || null),
    h('div', { class: 'card-body' + (flush ? ' flush' : '') }, body));
}
function meter(v, max) {
  if (!max) return h('span', { class: 'muted' }, '-');
  const p = Math.min(100, 100 * v / max);
  return h('div', { class: 'row-flex', style: 'flex-wrap:nowrap' }, h('div', { class: 'meter' + (p >= 90 ? ' crit' : p >= 70 ? ' warn' : ''), style: 'flex:1' }, h('span', { style: `width:${p}%` })),
    h('span', { class: 'muted', style: 'width:42px;text-align:right' }, p.toFixed(0) + '%'));
}

// ------------------------------------------------------------ 세션
ROUTES.sessions = async (view, rest, params) => {
  if (rest[0]) return sessionDetail(view, rest[0], params);
  const st = { hours: params.hours || '168', alias: params.alias || '', q: params.q || '', offset: 0, limit: 50 };
  const f = await filtersData();
  let last;
  const tbl = h('div');
  const load = async () => {
    setParams({ hours: st.hours, alias: st.alias, q: st.q });
    last = await api('sessions' + qs(st));
    put(tbl, table([
      { label: '마지막 활동', cls: 'nowrap', render: r => h('span', { title: fT(r.ended) }, fAgo(r.ended)) },
      { label: '세션 ID', cls: 'mono nowrap', render: r => short(r.session_id, 18) },
      { label: '에이전트', render: r => arr(r.aliases).map(a => h('span', { class: 'tag blue' }, a)) },
      { label: '모델', render: r => clip(arr(r.models).join(', '), 60) },
      { label: '요청', num: true, render: r => fN(r.requests) }, { label: '도구 호출', num: true, render: r => fN(r.tool_calls) },
      { label: '위험', num: true, render: r => r.risky ? h('span', { class: 'tag critical' }, fN(r.risky)) : '0' },
      { label: '실패', num: true, render: r => r.failures ? h('span', { class: 'tag critical' }, fN(r.failures)) : '0' },
      { label: '토큰', num: true, render: r => fN(r.tokens) }, { label: '비용', num: true, render: r => fUSD(r.spend) },
      { label: '소요', num: true, render: r => fDur(r.started, r.ended) }],
      last.rows, { onRow: r => location.hash = '#/sessions/' + encodeURIComponent(r.session_id), empty: '세션 없음' }),
      pager(last.total, st, load));
  };
  put(view, 
    pageHead('세션', '에이전트 작업 단위 목록. 묶음 기준: 에이전트가 요청에 실어 보낸 세션 식별자, 없으면 LiteLLM session_id', [csvButton('sessions', [['session_id', '세션'], ['aliases', '에이전트'], ['started', '시작'], ['ended', '종료'], ['requests', '요청'], ['tool_calls', '도구 호출'], ['risky', '위험'], ['failures', '실패'], ['tokens', '토큰'], ['spend', '비용']], () => last?.rows)]),
    h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; st.offset = 0; load(); }),
      sel('에이전트', f.aliases, st.alias, v => { st.alias = v; st.offset = 0; load(); }),
      search(st.q, '세션 ID·에이전트·명령 검색', v => { st.q = v; st.offset = 0; load(); })),
    h('div', { class: 'card' }, tbl));
  await load();
};

async function sessionDetail(view, sid, params) {
  const d = await api('sessions/' + encodeURIComponent(sid));
  const S = d.session;
  let mode = params.view || 'timeline', onlyTools = params.only === 'tools';
  const body = h('div');
  const draw = () => {
    setParams({ view: mode === 'timeline' ? '' : mode, only: onlyTools ? 'tools' : '' });
    if (mode === 'timeline') put(body, timeline(d.turns, onlyTools));
    else if (mode === 'calls') {
      const calls = d.turns.flatMap(t => t.tool_calls);
      put(body, h('div', { class: 'card' }, table([
        { label: '시각', cls: 'nowrap', render: r => fT(r.called_at) }, { label: '도구', key: 'tool_name' },
        { label: '명령', cls: 'cmd', render: r => clip(r.command, 400) }, { label: '위치', render: r => r.workdir },
        { label: '결과', render: exitTag }, { label: '위험', render: r => riskTag(r.risk_level) }],
        calls, { onRow: r => openToolCall(r.fmt, r.call_id) })));
    } else put(body, jsonView(d, { name: 'session-' + sid, openDepth: 2 }));
  };
  const seg = h('div', { class: 'seg' }, [['timeline', '타임라인'], ['calls', '도구 호출 표'], ['raw', '원문']].map(([k, t]) =>
    h('button', { class: mode === k ? 'on' : '', onclick: e => { mode = k; segOn(e); draw(); } }, t)));
  put(view, 
    h('div', { class: 'crumb' }, h('a', { href: '#/sessions' }, '세션'), ' / ', sid),
    pageHead('세션 상세', null, [h('a', { class: 'btn', href: '#/requests?hours=2160&session=' + encodeURIComponent(sid) }, '요청 로그에서 보기'),
      h('a', { class: 'btn', href: '#/tools?hours=2160&session=' + encodeURIComponent(sid) }, '도구 호출에서 보기')]),
    h('div', { class: 'kpis' }, kpi('요청', fN(S.requests), `실패 ${fN(S.failures)}`), kpi('도구 호출', fN(d.tool_call_total)),
      kpi('토큰', fN(S.tokens), `입력 ${fN(S.prompt_tokens)} · 출력 ${fN(S.completion_tokens)}`), kpi('비용', fUSD(S.spend)),
      kpi('소요', fDur(S.started, S.ended), `${fT(S.started)} 시작`)),
    card('세션 정보', kv([['세션 ID', h('span', { class: 'mono' }, S.session_id)], ['에이전트', arr(S.aliases).join(', ')], ['모델', arr(S.models).join(', ')],
      ['User-Agent', arr(S.user_agents).join(' / ')], ['요청 IP', arr(S.ips).join(', ')],
      ['묶음 기준', arr(S.session_sources).length ? `${arr(S.session_sources).join(', ')} (LiteLLM session_id ${fN(S.litellm_sessions)}개 묶음)` : 'LiteLLM session_id']]), null, true),
    h('div', { class: 'filters' }, seg, h('label', {}, h('input', { type: 'checkbox', checked: onlyTools, onchange: e => { onlyTools = e.target.checked; draw(); } }), '도구 호출 있는 요청만'),
      d.turns.length < S.requests ? h('span', { class: 'note' }, `앞 ${d.turns.length}건만 표시`) : null),
    body);
  draw();
}

function timeline(turns, onlyTools) {
  let prevUser = null;
  const out = [];
  turns.forEach((t, i) => {
    const showUser = t.user_text && t.user_text !== prevUser;
    if (t.user_text) prevUser = t.user_text;
    if (onlyTools && !t.tool_calls.length) return;
    out.push(h('div', { class: 'turn' },
      h('div', { class: 'turn-head' }, h('span', { class: 'idx' }, `#${i + 1}`), fT(t.start), statusTag(t.status), h('span', { class: 'tag' }, t.model || '-'),
        h('span', {}, `토큰 ${fN(t.tokens)}`), h('span', {}, fUSD(t.spend)), h('span', {}, fDur(t.start, t.end)), h('span', { class: 'spacer' }),
        h('button', { class: 'btn small', onclick: () => openRequest(t.request_id) }, '요청 원문')),
      h('div', { class: 'turn-body' },
        !t.stored ? h('div', { class: 'note' }, '본문 미저장 요청(LiteLLM 본문 저장 설정 이전 또는 실패 요청)') : null,
        showUser ? h('div', {}, h('div', { class: 'blk-label' }, '사용자 지시'), longText(t.user_text, 'blk-user', 1200)) : null,
        t.error ? h('div', {}, h('div', { class: 'blk-label' }, '오류'), h('pre', { class: 'json', style: 'margin:0' }, `${t.error.error_class || ''} ${t.error.error_code || ''}\n${t.error.error_message || ''}`)) : null,
        t.reasoning ? h('details', {}, h('summary', {}, '추론 요약'), h('div', { class: 'blk-reason', style: 'padding:4px 10px' }, t.reasoning)) : null,
        t.assistant_text ? h('div', {}, h('div', { class: 'blk-label' }, '모델 응답'), longText(t.assistant_text, 'blk-text', 2000)) : null,
        t.tool_calls.map(callCard))));
  });
  return out.length ? h('div', {}, out) : h('div', { class: 'empty' }, '표시할 요청 없음');
}
function longText(text, cls, n) {
  const e = h('div', { class: cls }, clip(text, n));
  if (text.length > n) e.append(' ', act(`[전체 ${fN(text.length)}자]`, () => { e.textContent = text; }));
  return e;
}
function callCard(c) {
  return h('div', { class: 'call' },
    h('div', { class: 'call-head' }, h('b', {}, c.tool_name), h('span', { class: 'tag' }, c.tool_type || '-'), exitTag(c), riskTag(c.risk_level),
      c.origin === 'history' ? h('span', { class: 'tag gray' }, '요청 이력에서 확인') : null,
      c.truncated ? h('span', { class: 'tag warn' }, '인자 잘림') : null,
      c.workdir ? h('span', { class: 'call-meta' }, '위치 ' + c.workdir) : null,
      h('span', { class: 'call-meta' }, fT(c.called_at, false)), h('span', { style: 'flex:1' }),
      h('button', { class: 'btn small', onclick: () => openToolCall(c.fmt, c.call_id) }, '원문')),
    h('div', { class: 'call-cmd' }, c.command || ''),
    c.output != null ? h('details', { class: 'out' }, h('summary', {}, `실행 결과 (${fN(c.output.length)}자${c.output_truncated ? ', 잘림' : ''})`), h('pre', {}, clip(c.output, 20000))) : h('div', { class: 'call-meta', style: 'padding:4px 10px' }, '실행 결과 없음'));
}

// ------------------------------------------------------------ 도구 호출
ROUTES.tools = async (view, _, params, preset = {}) => {
  const st = Object.assign({ hours: params.hours || '168', alias: params.alias || '', tool: params.tool || '', risk: params.risk || '',
    status: params.status || '', session: params.session || '', q: params.q || '', category: params.category || '',
    kind: params.kind || '', program: params.program || '', offset: 0, limit: 100 }, preset);
  const f = await filtersData();
  let last;
  const chips = h('div', { class: 'chips' }), tbl = h('div');
  const load = async () => {
    if (!preset.embed) setParams({ hours: st.hours, alias: st.alias, tool: st.tool, risk: st.risk, status: st.status, session: st.session, q: st.q,
      category: st.category, kind: st.kind, program: st.program });
    last = await api('tool-calls' + qs(st));
    put(chips, h('span', { class: 'chip' + (st.tool ? '' : ' on'), onclick: () => { st.tool = ''; st.offset = 0; load(); } }, '전체', h('b', {}, fN(last.by_tool.reduce((a, b) => a + b.n, 0)))),
      ...last.by_tool.map(b => h('span', { class: 'chip' + (st.tool === b.tool_name ? ' on' : ''), onclick: () => { st.tool = b.tool_name; st.offset = 0; load(); } }, b.tool_name, h('b', {}, fN(b.n)))));
    put(tbl, table([
      { label: '시각', cls: 'nowrap', render: r => fT(r.called_at) }, { label: '에이전트', key: 'key_alias' },
      { label: '세션', cls: 'mono nowrap', render: r => r.session_id ? h('a', { href: '#/sessions/' + encodeURIComponent(r.session_id) }, short(r.session_id, 10)) : '-' },
      { label: '도구', render: r => h('span', {}, r.tool_name, ' ', catTag(r)) }, { label: '명령', cls: 'cmd', render: r => clip(r.command, 300) },
      { label: '위치', render: r => clip(r.workdir, 40) }, { label: '결과', render: exitTag },
      { label: '출력', num: true, render: r => r.output_len != null ? fN(r.output_len) + '자' : '-' },
      { label: '위험', render: r => riskTag(r.risk_level) }],
      last.rows, { onRow: r => openToolCall(r.fmt, r.call_id), empty: '도구 호출 없음' }), pager(last.total, st, load));
  };
  const filterRow = h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; st.offset = 0; load(); }),
    sel('에이전트', f.aliases, st.alias, v => { st.alias = v; st.offset = 0; load(); }),
    preset.risk ? sel('등급', [['any', '전체 등급'], ['high', '높음'], ['medium', '중간'], ['low', '낮음']], st.risk, v => { st.risk = v; st.offset = 0; load(); }, { all: null })
      : sel('위험', [['any', '감지 건만'], ['high', '높음'], ['medium', '중간'], ['low', '낮음']], st.risk, v => { st.risk = v; st.offset = 0; load(); }),
    sel('결과', [['error', '오류·비정상 종료'], ['nooutput', '결과 없음']], st.status, v => { st.status = v; st.offset = 0; load(); }),
    st.session ? h('span', { class: 'tag blue' }, '세션 ' + short(st.session, 12), ' ', act('×', e => { st.session = ''; e.target.parentNode.remove(); st.offset = 0; load(); })) : null,
    ...[['category', '분류'], ['kind', '종류'], ['program', '명령']].filter(([k]) => st[k] && !preset[k]).map(([k, t]) =>
      h('span', { class: 'tag blue' }, `${t} ${st[k]} `, act('×', e => { st[k] = ''; e.target.parentNode.remove(); st.offset = 0; load(); }))),
    search(st.q, '명령·인자·결과 전체 검색', v => { st.q = v; st.offset = 0; load(); }));
  const out = h('div', {}, filterRow, chips, h('div', { class: 'card' }, tbl));
  if (preset.embed) { await load(); return out; }
  put(view, pageHead('도구 호출', '에이전트가 모델 응답으로 요청한 도구 실행(명령·인자)과 다음 요청에 실린 실행 결과', [
    csvButton('tool-calls', [['called_at', '시각'], ['key_alias', '에이전트'], ['session_id', '세션'], ['tool_name', '도구'], ['command', '명령'], ['workdir', '위치'], ['exit_code', '종료 코드'], ['risk_level', '위험'], ['call_id', '호출 ID']], () => last?.rows)]), out);
  await load();
};

// ------------------------------------------------------------ 요청 로그
ROUTES.requests = async (view, rest, params) => {
  if (rest[0]) { openRequest(rest[0]); }
  const st = { hours: params.hours || '24', alias: params.alias || '', model: params.model || '', status: params.status || '',
    call_type: params.call_type || '', session: params.session || '', key: params.key || '', q: params.q || '', fulltext: params.fulltext === '1', fallback: params.fallback || '', offset: 0, limit: 50 };
  const f = await filtersData();
  let last;
  const tbl = h('div');
  const load = async () => {
    setParams({ ...st, offset: '', limit: '', fulltext: st.fulltext ? '1' : '' });
    last = await api('requests' + qs(st));
    put(tbl, table([
      { label: '시각', cls: 'nowrap', render: r => fT(r.startTime) }, { label: '상태', render: r => statusTag(r.status) },
      { label: '유형', render: r => h('span', { class: 'tag' }, r.call_type) },
      { label: '요청 ID', cls: 'mono nowrap', render: r => short(r.request_id, 14) },
      { label: '에이전트', key: 'alias' }, { label: '모델', render: r => r.fallbacks ? h('span', {}, r.model_group, ' ', h('span', { class: 'tag warn', title: '폴백 응답' }, `폴백: ${r.original_model_group} →`)) : (r.model_group || r.model) },
      { label: '입력', num: true, render: r => fN(r.prompt_tokens) }, { label: '출력', num: true, render: r => fN(r.completion_tokens) },
      { label: '비용', num: true, render: r => fUSD(r.spend) }, { label: '소요', num: true, render: r => fDur(r.startTime, r.endTime) },
      { label: '도구', num: true, render: r => r.tool_calls ? fN(r.tool_calls) : '' },
      { label: '세션', cls: 'mono nowrap', render: r => r.session_id ? h('a', { href: '#/sessions/' + encodeURIComponent(r.session_id) }, short(r.session_id, 10)) : '-' },
      { label: '본문', num: true, render: r => r.req_len > 4 ? fBytes(r.req_len + r.resp_len) : h('span', { class: 'muted' }, '미저장') },
      { label: '오류', render: r => clip(r.error, 80) }],
      last.rows, { onRow: r => openRequest(r.request_id), empty: '요청 없음' }), pager(last.total, st, load));
  };
  const reset = (k) => v => { st[k] = v; st.offset = 0; load(); };
  put(view, 
    pageHead('요청 로그', 'LiteLLM 요청 1건 = 1행. 행 선택 시 요청·응답·메타데이터 원문', [csvButton('requests', [['startTime', '시각'], ['status', '상태'], ['call_type', '유형'], ['request_id', '요청 ID'], ['alias', '에이전트'], ['model', '모델'], ['prompt_tokens', '입력'], ['completion_tokens', '출력'], ['spend', '비용'], ['session_id', '세션'], ['error', '오류']], () => last?.rows)]),
    h('div', { class: 'filters' }, rangeSel(st.hours, reset('hours')), sel('에이전트', f.aliases, st.alias, reset('alias')),
      sel('모델', f.models, st.model, reset('model')), sel('상태', [['success', '성공'], ['failure', '실패']], st.status, reset('status')),
      sel('유형', f.call_types, st.call_type, reset('call_type')),
      st.session ? h('span', { class: 'tag blue' }, '세션 ' + short(st.session, 12), ' ', act('×', e => { e.target.parentNode.remove(); reset('session')(''); })) : null,
      st.key ? h('span', { class: 'tag blue' }, '키 ' + short(st.key, 10), ' ', act('×', e => { e.target.parentNode.remove(); reset('key')(''); })) : null,
      sel('폴백', [['any', '폴백 응답만']].concat(st.fallback && st.fallback !== 'any' ? [[st.fallback, st.fallback.replace('>', ' → ')]] : []), st.fallback, reset('fallback')),
      search(st.q, '요청 ID·세션·모델 검색', reset('q')),
      h('label', {}, h('input', { type: 'checkbox', checked: st.fulltext, onchange: e => { st.fulltext = e.target.checked; if (st.q) load(); } }), '본문 포함 검색')),
    h('div', { class: 'card' }, tbl));
  await load();
};

// ------------------------------------------------------------ 오류
ROUTES.errors = async (view, _, params) => {
  const st = { hours: params.hours || '168', alias: params.alias || '', offset: 0, limit: 100 };
  const f = await filtersData();
  const groups = h('div'), tbl = h('div');
  const load = async () => {
    setParams({ hours: st.hours, alias: st.alias });
    const d = await api('errors' + qs(st));
    put(groups, table([{ label: '오류 유형', key: 'error_class' }, { label: '코드', key: 'error_code' },
      { label: '건수', num: true, render: r => fN(r.n) }, { label: '마지막', render: r => fT(r.last) }], d.groups, { empty: '오류 없음' }));
    put(tbl, table([
      { label: '시각', cls: 'nowrap', render: r => fT(r.startTime) }, { label: '에이전트', key: 'alias' }, { label: '유형', key: 'call_type' },
      { label: '모델', key: 'model' }, { label: '오류', render: r => h('span', {}, h('b', {}, r.error_class || ''), ' ', r.error_code || '') },
      { label: '내용', cls: 'cmd', render: r => clip(r.error_message, 300) }, { label: 'IP', key: 'requester_ip_address' }],
      d.rows, { onRow: r => openRequest(r.request_id), empty: '오류 없음' }), pager(d.total, st, load));
  };
  put(view, pageHead('오류', '실패 요청(LiteLLM status=failure)과 오류 원문'),
    h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; st.offset = 0; load(); }), sel('에이전트', f.aliases, st.alias, v => { st.alias = v; st.offset = 0; load(); })),
    card('유형별 집계', groups, null, true), card('오류 목록', tbl, null, true));
  await load();
};

// ------------------------------------------------------------ 위험 감지
ROUTES.risk = async (view, rest, params) => {
  let tab = params.tab || 'hits';
  const body = h('div');
  const draw = async () => {
    setParams({ tab: tab === 'hits' ? '' : tab });
    if (tab === 'hits') put(body, await ROUTES.tools(view, [], { hours: params.hours || '720', risk: params.risk || 'any' }, { risk: params.risk || 'any', embed: true }));
    else put(body, await rulesView());
  };
  put(view, pageHead('위험 감지', '도구 호출의 명령·인자에 감지 규칙(정규식)을 적용한 결과'),
    h('div', { class: 'filters' }, h('div', { class: 'seg' }, [['hits', '감지 내역'], ['rules', '감지 규칙']].map(([k, t]) =>
      h('button', { class: tab === k ? 'on' : '', onclick: e => { tab = k; segOn(e); draw(); } }, t)))), body);
  await draw();
};
async function rulesView() {
  const d = await api('risk-rules');
  const edit = (r = {}) => {
    const name = h('input', { type: 'text', value: r.name || '' }), pattern = h('input', { type: 'text', value: r.pattern || '', class: 'mono' });
    const sev = sel(null, [['high', '높음'], ['medium', '중간'], ['low', '낮음']], r.severity || 'medium', () => { }, { all: null });
    const note = h('input', { type: 'text', value: r.note || '' });
    const en = h('input', { type: 'checkbox', checked: r.enabled ?? true });
    openModal(r.id ? '감지 규칙 수정' : '감지 규칙 추가', [field('이름', name), field('정규식', pattern, 'Python 정규식, 대소문자 무시. 명령과 인자 원문에 적용'),
      field('등급', sev), field('메모', note), h('label', { class: 'row-flex' }, en, '사용')],
      [h('button', { class: 'btn', onclick: closeModal }, '취소'), h('button', { class: 'btn primary', onclick: async () => {
        const body = { name: name.value.trim(), pattern: pattern.value, severity: sev.value, note: note.value || null, enabled: en.checked };
        try { await api(r.id ? 'risk-rules/' + r.id : 'risk-rules', { method: r.id ? 'PATCH' : 'POST', body }); closeModal(); toast('저장 완료'); route(); }
        catch (e) { toast(e.message, true); }
      } }, '저장')]);
  };
  return h('div', {},
    h('div', { class: 'filters' }, h('button', { class: 'btn primary', disabled: !ME.admin, onclick: () => edit() }, '규칙 추가'),
      h('span', { class: 'note' }, '규칙 변경 시 기존 도구 호출 전체 재판정')),
    h('div', { class: 'card' }, table([
      { label: 'ID', key: 'id' }, { label: '이름', key: 'name' }, { label: '정규식', cls: 'cmd', key: 'pattern' },
      { label: '등급', render: r => riskTag(r.severity) }, { label: '사용', render: r => r.enabled ? '사용' : h('span', { class: 'muted' }, '중지') },
      { label: '감지', num: true, render: r => fN(r.hits) }, { label: '수정', render: r => `${r.updated_by} · ${fT(r.updated_at)}` },
      { label: '', render: r => h('div', { class: 'row-flex' }, h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => edit(r) }, '수정'),
        h('button', { class: 'btn small danger', disabled: !ME.admin, onclick: () => confirmBox('감지 규칙 삭제', `규칙 "${r.name}" 삭제`, '삭제', async () => {
          try { await api('risk-rules/' + r.id, { method: 'DELETE' }); toast('삭제 완료'); route(); } catch (e) { toast(e.message, true); } }) }, '삭제')) }],
      d.rows)));
}

// ------------------------------------------------------------ 키
async function keysTab(view) {
  const [d, teams] = await Promise.all([api('keys'), api('teams')]);
  put(view, pageHead('키', 'LiteLLM 가상 키. 발급·수정·차단·삭제는 LiteLLM 관리 API 경유, 작업 이력 기록', [
    csvButton('keys', [['key_alias', '별칭'], ['key_name', '키'], ['team_alias', '팀'], ['spend', '사용'], ['max_budget', '예산'], ['budget_duration', '주기'], ['expires', '만료'], ['blocked', '차단'], ['last_request', '마지막 요청']], () => d.rows),
    h('button', { class: 'btn primary', disabled: !ME.admin, onclick: () => keyForm(null, teams.rows) }, '키 발급')]),
    h('div', { class: 'card' }, table([
      { label: '별칭', render: r => h('b', {}, r.key_alias || '-') }, { label: '키', cls: 'mono nowrap', key: 'key_name' },
      { label: '팀', render: r => r.team_alias || short(r.team_id, 10) },
      { label: '사용 / 예산', num: true, render: r => `${fUSD(r.spend)} / ${r.max_budget ? fUSD(r.max_budget) : '없음'}` },
      { label: '사용률', render: r => meter(r.spend, r.max_budget) }, { label: '주기', key: 'budget_duration' },
      { label: '모델', render: r => arr(r.models).length ? clip(arr(r.models).join(', '), 50) : '전체' },
      { label: '만료', render: r => r.expires ? fT(r.expires) : '없음' },
      { label: '마지막 요청', render: r => r.last_request ? fAgo(r.last_request) : '-' },
      { label: '상태', render: r => r.blocked ? h('span', { class: 'tag critical' }, '차단') : h('span', { class: 'tag good' }, '사용') },
      { label: '생성', render: r => fT(r.created_at) }],
      d.rows, { onRow: r => openKey(r.token, teams.rows) })));
};
function keyForm(k, teams) {
  const v = k || {};
  const alias = h('input', { type: 'text', value: v.key_alias || '' });
  const team = sel(null, (teams || []).map(t => [t.team_id, t.team_alias || t.team_id]), v.team_id || '', () => { }, { all: '팀 없음' });
  const budget = h('input', { type: 'number', step: '0.01', min: '0', value: v.max_budget ?? '' });
  const dur = sel(null, [['1d', '1일'], ['7d', '7일'], ['30d', '30일']], v.budget_duration || '30d', () => { }, { all: '초기화 없음' });
  const models = h('input', { type: 'text', value: arr(v.models).join(', '), placeholder: '비우면 팀·전체 모델' });
  const expires = h('input', { type: 'text', placeholder: '예: 90d (비우면 만료 없음)' });
  const rpm = h('input', { type: 'number', min: '0', value: v.rpm_limit ?? '' }), tpm = h('input', { type: 'number', min: '0', value: v.tpm_limit ?? '' });
  openModal(k ? `키 수정: ${v.key_alias || v.key_name}` : '키 발급', [
    field('별칭', alias, '에이전트 구분 이름(로그의 에이전트 열)'), field('팀', team), field('예산(USD)', budget), field('예산 초기화 주기', dur),
    field('허용 모델', models, '쉼표로 구분'), k ? null : field('유효 기간', expires), h('div', { class: 'split' }, field('분당 요청 한도', rpm), field('분당 토큰 한도', tpm))],
    [h('button', { class: 'btn', onclick: closeModal }, '취소'), h('button', { class: 'btn primary', onclick: async () => {
      const num = x => x.value === '' ? null : Number(x.value);
      const body = { key_alias: alias.value.trim(), team_id: team.value || null, max_budget: num(budget), budget_duration: dur.value || null,
        models: models.value.split(',').map(x => x.trim()).filter(Boolean), rpm_limit: num(rpm), tpm_limit: num(tpm) };
      if (!k && expires.value.trim()) body.duration = expires.value.trim();
      try {
        if (k) { await api('keys/' + encodeURIComponent(k.token), { method: 'PATCH', body }); closeModal(); toast('수정 완료'); closeDrawer(); route(); }
        else {
          const r = await api('keys', { method: 'POST', body });
          openModal('키 발급 완료', [h('div', {}, '키 값은 이 화면에서 한 번만 표시. 닫기 전 복사 필요'), h('div', { class: 'secret-box' }, r.key),
            kv([['별칭', r.key_alias], ['예산', r.max_budget != null ? fUSD(r.max_budget) : '없음'], ['만료', r.expires ? fT(r.expires) : '없음']])],
            [h('button', { class: 'btn', onclick: () => { navigator.clipboard.writeText(r.key); toast('복사 완료'); } }, '복사'),
              h('button', { class: 'btn primary', onclick: () => { closeModal(); route(); } }, '닫기')]);
        }
      } catch (e) { toast(e.message, true); }
    } }, k ? '저장' : '발급')]);
}
async function openKey(token, teams) {
  let data;
  const load = async () => data || (data = await api('keys/' + encodeURIComponent(token)));
  const d0 = await load();
  const r = d0.row;
  if (!teams) teams = (await api('teams')).rows;
  const act = async (path, method, msg) => { try { await api(path, { method }); toast(msg); closeDrawer(); route(); } catch (e) { toast(e.message, true); } };
  openDrawer(`키 ${r.key_alias || r.key_name}`, [
    { label: '요약', render: () => h('div', {},
      kv([['별칭', r.key_alias], ['키', h('span', { class: 'mono' }, r.key_name)], ['키 해시', h('span', { class: 'mono' }, r.token)],
        ['상태', r.blocked ? h('span', { class: 'tag critical' }, '차단') : h('span', { class: 'tag good' }, '사용')],
        ['팀', r.team_id], ['사용자', r.user_id], ['사용 / 예산', `${fUSD(r.spend)} / ${r.max_budget ? fUSD(r.max_budget) : '없음'}`],
        ['예산 주기', `${r.budget_duration || '없음'} (다음 초기화 ${fT(r.budget_reset_at)})`], ['허용 모델', arr(r.models).join(', ') || '전체'],
        ['한도', `RPM ${r.rpm_limit ?? '-'} · TPM ${r.tpm_limit ?? '-'} · 동시 ${r.max_parallel_requests ?? '-'}`],
        ['만료', r.expires ? fT(r.expires) : '없음'], ['생성', `${fT(r.created_at)} · ${r.created_by || '-'}`], ['수정', `${fT(r.updated_at)} · ${r.updated_by || '-'}`]]),
      h('h4', {}, '최근 30일 사용'),
      table([{ label: '날짜', render: u => fT(u.d).slice(0, 6) }, { label: '요청', num: true, render: u => fN(u.n) }, { label: '토큰', num: true, render: u => fN(u.tokens) }, { label: '비용', num: true, render: u => fUSD(u.spend) }], d0.usage),
      h('div', { class: 'row-flex', style: 'margin-top:12px' }, h('a', { class: 'btn', href: '#/requests?hours=720&key=' + encodeURIComponent(r.token), onclick: closeDrawer }, '이 키의 요청 로그'))) },
    { label: 'DB 원문', render: () => jsonView(r, { name: 'key-' + (r.key_alias || r.token) }) },
    { label: 'LiteLLM key/info 원문', render: () => jsonView(d0.litellm_key_info, { name: 'key-info-' + (r.key_alias || r.token) }) },
  ], { actions: ME.admin ? [
    h('button', { class: 'btn', onclick: () => keyForm(r, teams) }, '수정'),
    r.blocked ? h('button', { class: 'btn', onclick: () => act(`keys/${token}/unblock`, 'POST', '차단 해제 완료') }, '차단 해제')
      : h('button', { class: 'btn danger', onclick: () => confirmBox('키 차단', `키 "${r.key_alias || r.key_name}" 차단. 이 키의 모든 요청 거부`, '차단', () => act(`keys/${token}/block`, 'POST', '차단 완료')) }, '차단'),
    h('button', { class: 'btn danger', onclick: () => confirmBox('키 삭제', `키 "${r.key_alias || r.key_name}" 삭제. 되돌릴 수 없음`, '삭제', () => act(`keys/${token}`, 'DELETE', '삭제 완료')) }, '삭제')] : null });
}

// ------------------------------------------------------------ 팀·사용자·모델
async function teamsTab(view) {
  const d = await api('teams');
  put(view, pageHead('팀', 'LiteLLM 팀(등급). 팀 예산·허용 모델이 소속 키에 적용', [h('button', { class: 'btn primary', disabled: !ME.admin, onclick: () => teamForm() }, '팀 생성')]),
    h('div', { class: 'card' }, table([
      { label: '팀', render: r => h('b', {}, r.team_alias || '-') }, { label: 'ID', cls: 'mono', render: r => short(r.team_id, 14) },
      { label: '허용 모델', render: r => arr(r.models).length ? `${arr(r.models).length}개` : '전체' },
      { label: '사용 / 예산', num: true, render: r => `${fUSD(r.spend)} / ${r.max_budget ? fUSD(r.max_budget) : '없음'}` },
      { label: '사용률', render: r => meter(r.spend, r.max_budget) }, { label: '주기', key: 'budget_duration' },
      { label: '키', num: true, render: r => fN(r.key_count) }, { label: '구성원', num: true, render: r => fN(arr(r.members_with_roles).length) },
      { label: '상태', render: r => r.blocked ? h('span', { class: 'tag critical' }, '차단') : h('span', { class: 'tag good' }, '사용') },
      { label: '생성', render: r => fT(r.created_at) }], d.rows, { onRow: r => openTeam(r.team_id) })));
};
function teamForm(t) {
  const v = t || {};
  const alias = h('input', { type: 'text', value: v.team_alias || '' });
  const budget = h('input', { type: 'number', step: '0.01', min: '0', value: v.max_budget ?? '' });
  const dur = sel(null, [['1d', '1일'], ['7d', '7일'], ['30d', '30일']], v.budget_duration || '30d', () => { }, { all: '초기화 없음' });
  const models = h('textarea', { rows: 4 }, arr(v.models).join(', '));
  openModal(t ? `팀 수정: ${v.team_alias}` : '팀 생성', [field('팀 이름', alias), field('예산(USD)', budget), field('예산 초기화 주기', dur), field('허용 모델', models, '쉼표로 구분, 비우면 전체')],
    [h('button', { class: 'btn', onclick: closeModal }, '취소'), h('button', { class: 'btn primary', onclick: async () => {
      const body = { team_alias: alias.value.trim(), max_budget: budget.value === '' ? null : Number(budget.value), budget_duration: dur.value || null,
        models: models.value.split(',').map(x => x.trim()).filter(Boolean) };
      try { await api(t ? 'teams/' + encodeURIComponent(t.team_id) : 'teams', { method: t ? 'PATCH' : 'POST', body }); closeModal(); closeDrawer(); toast('저장 완료'); route(); }
      catch (e) { toast(e.message, true); }
    } }, '저장')]);
}
async function openTeam(tid) {
  const d = await api('teams/' + encodeURIComponent(tid));
  const r = d.row;
  openDrawer(`팀 ${r.team_alias || tid}`, [
    { label: '요약', render: () => h('div', {}, kv([['팀', r.team_alias], ['ID', h('span', { class: 'mono' }, r.team_id)],
      ['사용 / 예산', `${fUSD(r.spend)} / ${r.max_budget ? fUSD(r.max_budget) : '없음'}`], ['주기', `${r.budget_duration || '없음'} (다음 초기화 ${fT(r.budget_reset_at)})`],
      ['허용 모델', arr(r.models).join(', ') || '전체'], ['한도', `RPM ${r.rpm_limit ?? '-'} · TPM ${r.tpm_limit ?? '-'}`]]),
      h('h4', {}, '소속 키'), table([{ label: '별칭', key: 'key_alias' }, { label: '사용', num: true, render: k => fUSD(k.spend) }, { label: '예산', num: true, render: k => k.max_budget ? fUSD(k.max_budget) : '없음' },
        { label: '상태', render: k => k.blocked ? '차단' : '사용' }], d.keys, { onRow: k => openKey(k.token) })) },
    { label: '원문', render: () => jsonView(r, { name: 'team-' + (r.team_alias || tid) }) },
  ], { actions: ME.admin ? [h('button', { class: 'btn', onclick: () => teamForm(r) }, '수정')] : null });
}
async function usersTab(view) {
  const d = await api('users');
  put(view, pageHead('사용자', 'LiteLLM 관리 화면 사용자(내부 사용자). 조회 전용'),
    h('div', { class: 'card' }, table([{ label: '사용자 ID', key: 'user_id' }, { label: '이메일', key: 'user_email' }, { label: '권한', render: r => h('span', { class: 'tag blue' }, r.user_role) },
      { label: '팀', render: r => fN(arr(r.teams).length) }, { label: '사용', num: true, render: r => fUSD(r.spend) }, { label: '예산', num: true, render: r => r.max_budget ? fUSD(r.max_budget) : '없음' },
      { label: '생성', render: r => fT(r.created_at) }], d.rows,
      { onRow: r => openDrawer('사용자 ' + r.user_id, [{ label: '원문', render: () => jsonView(r, { name: 'user-' + r.user_id }) }]) })));
};
ROUTES.models = async (view, _, params) => {
  const st = { hours: params.hours || '168' };
  const d = await api('models' + qs(st));
  const rows = d.models.map(m => ({ ...m, _s: d.stats[m.model_name] || {} }));
  const per1m = v => v == null ? '-' : '$' + (v * 1e6).toFixed(2);
  put(view, pageHead('모델', 'LiteLLM 등록 모델(/model/info)과 기간 내 사용 실적', [rangeSel(st.hours, v => { setParams({ hours: v }); route(); })]),
    d.error ? h('div', { class: 'card' }, h('div', { class: 'card-body' }, '모델 정보 조회 실패: ' + JSON.stringify(d.error))) : null,
    h('div', { class: 'card' }, table([
      { label: '모델 이름', render: r => h('b', {}, r.model_name) }, { label: '실제 모델', cls: 'mono', render: r => r.litellm_params?.model },
      { label: '공급자', render: r => r.model_info?.litellm_provider }, { label: '최대 입력', num: true, render: r => fN(r.model_info?.max_input_tokens) },
      { label: '최대 출력', num: true, render: r => fN(r.model_info?.max_output_tokens) },
      { label: '입력 단가/1M', num: true, render: r => per1m(r.model_info?.input_cost_per_token) }, { label: '출력 단가/1M', num: true, render: r => per1m(r.model_info?.output_cost_per_token) },
      { label: '요청', num: true, render: r => fN(r._s.n || 0) }, { label: '실패', num: true, render: r => fN(r._s.fail || 0) },
      { label: '중앙값', num: true, render: r => fSec(r._s.p50) }, { label: '비용', num: true, render: r => fUSD(r._s.spend || 0) },
      { label: '마지막 사용', render: r => r._s.last ? fAgo(r._s.last) : '-' }],
      rows, { onRow: r => openDrawer('모델 ' + r.model_name, [{ label: '원문', render: () => jsonView(r, { name: 'model-' + r.model_name, openDepth: 1 }) }]) })));
};

// ------------------------------------------------------------ 사용량
ROUTES.usage = async (view, _, params) => {
  const st = { days: params.days || '30', group: params.group || 'alias', metric: params.metric || 'spend' };
  const body = h('div');
  const MET = { spend: ['비용', fUSD], n: ['요청', fN], tokens: ['토큰', fN] };
  const load = async () => {
    setParams(st);
    const d = await api('usage' + qs({ days: st.days, group: st.group }));
    const [mLabel, mFmt] = MET[st.metric];
    const t1 = new Date(), t0 = new Date(Date.now() - st.days * 86400e3);
    put(body, 
      card(`일별 ${mLabel}`, stackedBars(d.daily, { x: 'd', g: 'g', y: st.metric, bucket: 'day', buckets: d.buckets, t0, t1, scope: 'usage-' + st.group, fmtY: mFmt })),
      card('합계', table([{ label: '구분', render: r => h('span', {}, h('span', { class: 'dot', style: `background:${colorOf(r.g, 'usage-' + st.group)}` }), r.g) },
        { label: '요청', num: true, render: r => fN(r.n) }, { label: '실패', num: true, render: r => fN(r.fail) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '토큰', num: true, render: r => fN(r.tokens) }, { label: '비용', num: true, render: r => fUSD(r.spend) }], d.totals),
        csvButton('usage-daily', [['d', '날짜'], ['g', '구분'], ['n', '요청'], ['tokens', '토큰'], ['prompt_tokens', '입력'], ['completion_tokens', '출력'], ['spend', '비용']], () => d.daily), true));
  };
  put(view, pageHead('사용량', 'LiteLLM 요청 로그 기준 일별 집계'),
    h('div', { class: 'filters' }, sel('기간', [['7', '7일'], ['30', '30일'], ['90', '90일']], st.days, v => { st.days = v; load(); }, { all: null }),
      sel('묶음', [['alias', '에이전트(키)'], ['model', '모델'], ['team', '팀'], ['call_type', '호출 유형'], ['status', '상태']], st.group, v => { st.group = v; load(); }, { all: null }),
      h('div', { class: 'seg' }, Object.entries(MET).map(([k, [t]]) => h('button', { class: st.metric === k ? 'on' : '', onclick: e => { st.metric = k; segOn(e); load(); } }, t)))),
    body);
  await load();
};

// ------------------------------------------------------------ 작업 이력·수집 상태
ROUTES.audit = async (view) => {
  const d = await api('audit');
  const ACT = { 'key.create': '키 발급', 'key.update': '키 수정', 'key.block': '키 차단', 'key.unblock': '키 차단 해제', 'key.delete': '키 삭제',
    'team.create': '팀 생성', 'team.update': '팀 수정', 'risk_rule.create': '규칙 추가', 'risk_rule.update': '규칙 수정', 'risk_rule.delete': '규칙 삭제', 'indexer.rebuild': '재색인',
    'tool_category.create': '분류 기준 추가', 'tool_category.update': '분류 기준 수정', 'tool_category.delete': '분류 기준 삭제',
    'source.check': '연결 점검', 'source.update': '출처 정보 수정', 'orch.intervene': '오케스트레이션 보드 개입' };
  put(view, pageHead('작업 이력', '이 포털에서 실행한 변경 작업(키·팀·감지 규칙·분류 기준·출처·연결 점검·재색인)'),
    h('div', { class: 'card' }, table([{ label: '시각', cls: 'nowrap', render: r => fT(r.at) }, { label: '작업자', key: 'actor' },
      { label: '작업', render: r => ACT[r.action] || r.action }, { label: '대상', cls: 'mono', render: r => `${r.target_type || ''} ${short(r.target_id, 16)}` },
      { label: '결과', render: r => r.ok ? h('span', { class: 'tag good' }, '성공') : h('span', { class: 'tag critical' }, '실패') }],
      d.rows, { empty: '작업 이력 없음', onRow: r => openDrawer('작업 이력 #' + r.id, [{ label: '원문', render: () => jsonView(r, { name: 'audit-' + r.id, openDepth: 3 }) }]) })));
};
ROUTES.system = async (view) => {
  const d = await api('system');
  const c = d.counts, ix = d.indexer || {};
  put(view, pageHead('수집 상태', 'LiteLLM 요청 로그 → 도구 호출 색인 상태', [
    h('button', { class: 'btn', disabled: !ME.admin, onclick: () => confirmBox('전체 재색인', '도구 호출 색인 전체 삭제 후 LiteLLM 로그에서 다시 생성', '재색인', async () => {
      try { const r = await api('system/reindex', { method: 'POST' }); toast(`재색인 완료: 로그 ${fN(r.rows)}건`); route(); } catch (e) { toast(e.message, true); } }, false) }, '전체 재색인')]),
    h('div', { class: 'kpis' }, kpi('LiteLLM 로그', fN(c.spend_logs), `본문 저장 ${fN(c.with_body)}건 · ${c.spend_logs_size}`), kpi('도구 호출', fN(c.tool_calls), `결과 ${fN(c.tool_outputs)}건`),
      kpi('잘림 포함 도구 호출', fN(c.truncated_calls), `결과 잘림 ${fN(c.truncated_outputs)}건 · DB 저장 한도 초과`), kpi('마지막 색인', fAgo(ix.last_run_at), `이번 ${fN(ix.last_rows)}건 확인`)),
    card('색인', kv([['상태', ix.last_error ? h('span', { class: 'tag critical' }, '오류') : ix.stale ? h('span', { class: 'tag warn' }, `지연(${fN(ix.stale_after_seconds)}초 초과)`) : h('span', { class: 'tag good' }, '정상')],
      ['기준 시각(워터마크)', fT(ix.watermark)], ['마지막 실행', `${fT(ix.last_run_at)} (${fSec(ix.lag_seconds)} 경과)`],
      ['미색인 구간', ix.backlog_seconds != null ? fSec(ix.backlog_seconds) : '-'],
      ['누적 처리', `${fN(ix.total_rows)}건 (요청 기준, 중복 제외)`],
      ['마지막 실행 요약', ix.last_run?.duration_ms != null ? `확인 ${fN(ix.last_run.scanned)}건 · 색인 ${fN(ix.last_run.indexed)}건 · 신규 ${fN(ix.last_run.new)}건 · ${fN(ix.last_run.duration_ms)}ms` : '-'],
      ['세션 묶음', `${fN(c.session_links)}건 (에이전트 세션 식별자로 다시 묶은 요청)`],
      ['마지막 오류', ix.last_error || '없음'], ['수집 범위', `${fT(c.oldest)} ~ ${fT(c.newest)}`],
      ['주기', `${fN(ix.interval_seconds)}초, 직전 ${fN(ix.overlap_minutes)}분 재확인`], ['표시 시간대', d.settings.display_tz]]), null, true),
    card('LiteLLM 연결', kv([['주소', d.settings.litellm_base], ['상태', d.litellm.status === 200 ? h('span', { class: 'tag good' }, '정상') : h('span', { class: 'tag critical' }, String(d.litellm.status))],
      ['관리자', d.settings.admin_users.join(', ')], ['원문 저장 한도', 'LiteLLM 기본 2,048자(MAX_STRING_LENGTH_PROMPT_IN_DB) 초과 문자열은 잘린 상태로 저장']]), null, true),
    card('원문', jsonView(d, { name: 'system' }), null, false));
};

// ------------------------------------------------------------ 공통: 분류 태그·순위 막대
const CAT_LABEL = { shell: '셸 명령', read: '파일 읽기', edit: '파일 수정', search: '검색', web: '웹', plan: '계획·할 일', mcp: 'MCP 도구', agent: '에이전트 호출', other: '기타' };
function catTag(r) {
  if (!r.category) return null;
  return h('span', { class: 'tag' + (r.kind === 'agent' ? ' blue' : '') }, CAT_LABEL[r.category] || r.category);
}
function rankBar(v, max) {
  const p = max ? Math.max(1, 100 * v / max) : 0;
  return h('div', { class: 'row-flex', style: 'flex-wrap:nowrap;min-width:160px' },
    h('div', { class: 'meter', style: 'flex:1' }, h('span', { style: `width:${p}%` })), h('b', { style: 'min-width:48px;text-align:right' }, fN(v)));
}
function failRate(fail, n) {
  if (!n) return '-';
  const p = 100 * fail / n;
  return h('span', { class: p >= 30 ? 'tag critical' : p >= 10 ? 'tag warn' : 'muted' }, `${p.toFixed(0)}% (${fN(fail)})`);
}
function rankTable(rows, cols, opts = {}) {
  return table([{ label: '순위', num: true, render: r => fN(rows.indexOf(r) + 1 + (opts.rankBase || 0)) }, ...cols], rows, opts);
}
function agentsCell(a) { const x = arr(a); return h('span', { title: x.join(', ') }, clip(x.join(', '), 40)); }

// ------------------------------------------------------------ 키 관리(키·팀·사용자)
ROUTES.keys = async (view, rest, params) => {
  const tab = params.tab || 'keys';
  const body = h('div');
  put(view, h('div', { class: 'filters' }, h('div', { class: 'seg' }, [['keys', '키'], ['teams', '팀'], ['users', '사용자']].map(([k, t]) =>
    h('button', { class: tab === k ? 'on' : '', onclick: () => { location.hash = '#/keys?tab=' + k; } }, t)))), body);
  await ({ keys: keysTab, teams: teamsTab, users: usersTab }[tab] || keysTab)(body);
};
ROUTES.teams = (v) => { location.hash = '#/keys?tab=teams'; };
ROUTES.users = (v) => { location.hash = '#/keys?tab=users'; };

// ------------------------------------------------------------ 오케스트레이션 모니터링 (게이트웨이 A2A 모니터링)
const ORCH_EV_KIND = {
  spawn: ['i-req', '작업 분기', 'blue'],
  report: ['i-rep', '작업 보고', 'good'],
  instruct: ['i-req', '추가 Role·지시', 'warn'],
  acp_call: ['i-to', 'ACP exec 요청', 'blue'],
  acp_reply: ['i-rep', 'ACP 답장 보고', 'good'],
};
const ORCH_SRC_LABEL = { claude: 'Claude 하위 에이전트', acp: 'ACP (acpx)', hermes: 'Hermes 위임', litellm: '게이트웨이 도구 호출' };
const ORCH_EDGE_KIND = {
  subagent: { label: '서브에이전트', cls: '' },
  fork: { label: '포크', cls: 'fork' },
  acp_exec: { label: 'ACP exec', cls: 'acp' },
  acp_session: { label: 'ACP 세션', cls: 'acp' },
  delegation: { label: '비동기 위임', cls: 'deleg' },
  agent_tool: { label: '에이전트 도구', cls: '' },
};

function buildOrchTree(nodes) {
  const list = nodes || [];
  const nodeIds = new Set(list.map(n => n.node_id));
  const byParent = new Map();
  for (const n of list) {
    const pid = (n.parent_node_id && nodeIds.has(n.parent_node_id)) ? n.parent_node_id : '__root__';
    if (!byParent.has(pid)) byParent.set(pid, []);
    byParent.get(pid).push(n);
  }
  const metaById = new Map();
  const metaByLabel = new Map();
  const ordered = [];
  let maxDepth = 0;
  let nestedCount = 0;

  const walk = (pid, prefix, depth, ancestors) => {
    const kids = byParent.get(pid) || [];
    let totalDesc = 0;
    kids.forEach((n, idx) => {
      const treePath = prefix ? `${prefix}.${idx + 1}` : `${idx + 1}`;
      const myAnc = new Set(ancestors);
      myAnc.add(pid);
      if (depth > maxDepth) maxDepth = depth;
      if (depth >= 2) nestedCount += 1;
      const meta = {
        node: n,
        treePath,
        depth,
        parentKey: pid,
        children: byParent.get(n.node_id) || [],
        ancestorIds: myAnc,
        descendantCount: 0,
      };
      metaById.set(n.node_id, meta);
      if (n.label) metaByLabel.set(n.label, meta);
      ordered.push(meta);
      const subDesc = walk(n.node_id, treePath, depth + 1, myAnc);
      meta.descendantCount = subDesc;
      totalDesc += 1 + subDesc;
    });
    return totalDesc;
  };

  walk('__root__', '', 1, new Set());
  return {
    roots: byParent.get('__root__') || [],
    byParent,
    metaById,
    metaByLabel,
    ordered,
    maxDepth,
    nestedCount,
  };
}

ROUTES.orchestration = async (view, rest, params) => {
  const st = {
    viewMode: params.view || 'split', // split(트리·TUI) | board(트리 보드)
    mode: params.mode || 'archive',   // archive(아카이빙 전체) | live(실시간/최근)
    hours: params.hours || '24',
    agent: params.agent || '',
    source: params.source || '',
    q: params.q || '',
    sid: rest[0] || params.sid || '',
    host: params.host || '',
    node: params.node || '',
    evFilter: params.ev || '',        // '' | report | instruct | acp
    chFilter: params.ch || '',        // '' | ch1 | ch2 ...
    tuiFilter: params.tui || 'all',   // all | tools | msgs | raw
    auto: params.auto === '1',
  };

  const kpiBox = h('div'), sessStrip = h('div'), boardWrap = h('div'), mainSplit = h('div', { class: 'orch-split' }), feedBox = h('div'), sessTableBox = h('div');
  const treePane = h('div', { class: 'orch-left' }), tuiPane = h('div', { class: 'orch-right' });
  mainSplit.append(treePane, tuiPane);

  let curDetail = null;
  let curTree = null;
  let curTui = null;
  let tuiLoading = false;
  let boardAbort = null;
  let inspectorOpen = true;
  let lastFitKey = '';
  const collapsedIds = new Set();
  const customPosBySession = new Map(); // `${host}::${sid}` -> Map<nodeKey, {x, y}>
  const boardTransform = { x: 24, y: 24, scale: 1 };

  const syncUrl = () => {
    setParams({
      view: st.viewMode === 'split' ? '' : st.viewMode,
      mode: st.mode === 'archive' ? '' : st.mode,
      hours: st.mode === 'live' && st.hours !== '24' ? st.hours : '',
      agent: st.agent,
      source: st.source,
      q: st.q,
      sid: st.sid,
      host: st.host,
      node: st.node,
      ev: st.evFilter,
      ch: st.chFilter,
      tui: st.tuiFilter === 'all' ? '' : st.tuiFilter,
      auto: st.auto ? '1' : '',
    });
  };

  const nodeDisplayTitle = (n) => {
    const isAcp = n.kind === 'acp_exec' || n.kind === 'acp_session';
    if (isAcp) return `${n.agent} (${n.role})`;
    return n.role || n.agent || '하위 에이전트';
  };

  const renderTui = () => {
    if (!curDetail) {
      put(tuiPane, card('TUI 실행 창', h('div', { class: 'empty' }, '오케스트레이션 세션 선택 필요')));
      return;
    }
    const nd = curDetail.nodes.find(n => n.node_id === st.node) || curDetail.nodes[0];
    if (!nd) {
      put(tuiPane, card('TUI 실행 창', h('div', { class: 'empty' }, '하위 에이전트 없음')));
      return;
    }
    const meta = curTree?.metaById.get(nd.node_id);
    const treePath = meta ? meta.treePath : nd.label;
    const isAcp = nd.kind === 'acp_exec' || nd.kind === 'acp_session';
    const headTitle = h('span', { class: 'row-flex' },
      h('span', { class: 'orch-ch-badge' + (isAcp ? ' acp' : '') }, treePath),
      logo(nd.agent, AGENT_LOGO, 'users'),
      h('b', {}, nodeDisplayTitle(nd)),
      h('span', { class: 'mono muted' }, `(${nd.label})`),
      h('span', { class: 'muted' }, '—'),
      h('span', {}, clip(nd.task || nd.node_id, 62)),
      acpStatus(nd.status));
    const filterSeg = h('div', { class: 'seg' }, [
      ['all', '전체 TUI'],
      ['tools', '명령·도구'],
      ['msgs', '지시·보고'],
      ['raw', '원문 JSON'],
    ].map(([k, label]) => h('button', {
      class: st.tuiFilter === k ? 'on' : '',
      onclick: () => { st.tuiFilter = k; syncUrl(); renderTui(); },
    }, label)));

    if (tuiLoading || !curTui || curTui.node.node_id !== nd.node_id) {
      put(tuiPane, card(headTitle, h('div', { class: 'tui-box' }, h('div', { class: 'tui-empty' }, 'TUI 실행 기록 불러오는 중')), filterSeg, true));
      return;
    }

    if (st.tuiFilter === 'raw') {
      put(tuiPane, card(headTitle, jsonView(curTui, { name: `tui-${treePath}-${nd.node_id}`, openDepth: 2 }), filterSeg));
      return;
    }

    const steps = (curTui.steps || []).filter(s0 => {
      if (st.tuiFilter === 'tools') return s0.kind === 'tool_call';
      if (st.tuiFilter === 'msgs') return s0.kind !== 'tool_call';
      return true;
    });

    const termHead = h('div', { class: 'tui-bar' },
      h('span', { class: 'mono' }, `[#${treePath} · ${nd.label}] agent=${nd.agent} role=${nd.role}`),
      nd.model ? h('span', { class: 'lf-m' }, logo(nd.model, MODEL_LOGO, 'models'), h('span', { class: 'mono' }, nd.model)) : null,
      nd.cwd ? h('span', { class: 'mono muted', title: nd.cwd }, `cwd=${clip(nd.cwd, 42)}`) : null,
      h('span', { style: 'flex:1' }),
      h('span', { class: 'mono' }, `도구 ${fN(nd.tool_calls)}회 · 보고 ${fN(nd.report_count)}회${nd.instruct_count ? ` · 추가지시 ${fN(nd.instruct_count)}회` : ''} · 소요 ${fSec(nd.duration_s)}`));

    const termBody = h('div', { class: 'tui-body' },
      !steps.length ? h('div', { class: 'tui-empty' }, '조건에 맞는 TUI 실행 단계 없음') : steps.map((s0, idx) => {
        if (s0.kind === 'tool_call') {
          const outLen = s0.output ? s0.output.length : 0;
          return h('div', { class: 'tui-step tui-tool' + (s0.is_error ? ' err' : '') },
            h('div', { class: 'tui-line-head' },
              h('span', { class: 'tui-seq' }, `#${idx + 1}`),
              h('span', { class: 'tui-time' }, fT(s0.at, false)),
              h('span', { class: 'tui-tag tool' }, s0.tool || 'tool'),
              s0.workdir ? h('span', { class: 'tui-cwd' }, s0.workdir) : null,
              s0.is_error ? h('span', { class: 'tui-tag err' }, '오류') : (s0.output != null ? h('span', { class: 'tui-tag ok' }, '출력 있음') : null)),
            h('pre', { class: 'tui-cmd' }, `$ ${s0.command || ''}`),
            s0.output != null ? h('details', { class: 'tui-out', open: idx >= steps.length - 3 || s0.is_error || outLen <= 360 },
              h('summary', {}, `실행 출력 (${fN(outLen)}자)`),
              h('pre', {}, clip(s0.output, 12000))) : null);
        }
        if (s0.kind === 'thinking') {
          return h('div', { class: 'tui-step tui-think' },
            h('div', { class: 'tui-line-head' },
              h('span', { class: 'tui-seq' }, `#${idx + 1}`),
              h('span', { class: 'tui-time' }, fT(s0.at, false)),
              h('span', { class: 'tui-tag think' }, '추론')),
            h('details', { class: 'tui-out' },
              h('summary', {}, clip(s0.text, 100)),
              h('pre', {}, s0.text)));
        }
        const isInstruct = s0.kind === 'instruct';
        const isPrompt = s0.kind === 'prompt';
        return h('div', { class: 'tui-step ' + (isInstruct ? 'tui-instruct' : isPrompt ? 'tui-prompt' : 'tui-reply') + (s0.is_error ? ' err' : '') },
          h('div', { class: 'tui-line-head' },
            h('span', { class: 'tui-seq' }, `#${idx + 1}`),
            h('span', { class: 'tui-time' }, fT(s0.at, false)),
            h('span', { class: 'tui-tag ' + (isInstruct ? 'instruct' : isPrompt ? 'prompt' : s0.is_error ? 'err' : 'reply') }, s0.title || s0.kind),
            s0.actor ? h('span', { class: 'tui-actor' }, s0.actor) : null),
          h('pre', { class: 'tui-msg' }, s0.text || ''));
      }));

    put(tuiPane, card(headTitle, h('div', { class: 'tui-box' }, termHead, termBody), filterSeg, true));
  };

  const cleanupBoardListeners = () => {
    if (boardAbort) {
      boardAbort.abort();
      boardAbort = null;
    }
  };

  const computeTreeLayout = (tree) => {
    const ROOT_W = 284, ROOT_H = 132;
    const NODE_W = 272, NODE_H = 122;
    const COL_GAP = 148;
    const ROW_GAP = 22;
    const SLOT_H = NODE_H + ROW_GAP;
    const PAD_X = 48, PAD_Y = 44;

    const pos = new Map();
    const xForDepth = (d) => d === 0 ? PAD_X : PAD_X + ROOT_W + COL_GAP + (d - 1) * (NODE_W + COL_GAP);

    let leafCursor = 0;
    const placeSubtree = (nodeId, depth) => {
      const kids = tree.byParent.get(nodeId) || [];
      const x = xForDepth(depth);
      if (!kids.length) {
        const y = PAD_Y + leafCursor * SLOT_H;
        leafCursor += 1;
        pos.set(nodeId, { x, y, w: NODE_W, h: NODE_H });
        return y;
      }
      const ys = kids.map(k => placeSubtree(k.node_id, depth + 1));
      const midY = (ys[0] + ys[ys.length - 1]) / 2;
      pos.set(nodeId, { x, y: midY, w: NODE_W, h: NODE_H });
      return midY;
    };

    const rootKids = tree.roots || [];
    if (!rootKids.length) {
      pos.set('__root__', { x: PAD_X, y: PAD_Y, w: ROOT_W, h: ROOT_H });
    } else {
      const ys = rootKids.map(k => placeSubtree(k.node_id, 1));
      const rootY = Math.max(PAD_Y, (ys[0] + ys[ys.length - 1]) / 2 + (NODE_H - ROOT_H) / 2);
      pos.set('__root__', { x: PAD_X, y: rootY, w: ROOT_W, h: ROOT_H });
    }
    return pos;
  };

  const drawBoard = () => {
    cleanupBoardListeners();
    if (st.viewMode !== 'board') {
      put(boardWrap);
      mainSplit.classList.remove('hidden');
      return;
    }
    mainSplit.classList.add('hidden');
    if (!curDetail || !curTree) {
      put(boardWrap, card('트리 보드', h('div', { class: 'empty' }, '오케스트레이션 세션 선택 필요')));
      return;
    }

    const S = curDetail.session;
    const nodes = curDetail.nodes || [];
    const events = curDetail.events || [];
    const sessKey = `${S.host}::${S.session_id}`;
    if (!customPosBySession.has(sessKey)) customPosBySession.set(sessKey, new Map());
    const customPos = customPosBySession.get(sessKey);

    const svNodeState = (n) => {
      if (n.status === 'running') return { key: 'work', label: '작업중' };
      if (n.status === 'failed' || n.error) {
        return { key: 'attn', label: '실패' };
      }
      return { key: 'wait', label: '완료' };
    };
    const stateCounts = { work: 0, wait: 0, attn: 0 };
    nodes.forEach(n => { stateCounts[svNodeState(n).key]++; });

    // 자동 트리 좌표 계산 후 사용자 드래그 커스텀 좌표 병합
    const layoutPos = computeTreeLayout(curTree);
    for (const [k, box] of layoutPos.entries()) {
      const ov = customPos.get(k);
      if (ov) {
        box.x = ov.x;
        box.y = ov.y;
      }
    }

    // 연결선 목록 (실제 부모 -> 자식 + 호출 방식 라벨)
    const edgeSpecs = curTree.ordered.map(m => {
      const n = m.node;
      const meta = ORCH_EDGE_KIND[n.kind] || { label: n.kind || '위임', cls: '' };
      const extra = n.instruct_count ? ` · 재지시 ${n.instruct_count}` : '';
      return {
        from: m.parentKey,
        to: n.node_id,
        kind: n.kind,
        cls: meta.cls,
        label: meta.label + extra,
      };
    });

    const activeNode = nodes.find(n => n.node_id === st.node) || nodes[0];
    const activeMeta = activeNode ? curTree.metaById.get(activeNode.node_id) : null;
    const activeChain = new Set(activeMeta ? [...activeMeta.ancestorIds, activeNode.node_id] : []);

    const svgEdges = s('svg', { class: 'sv-edges' });

    const measureLabelW = (text) => {
      let w = 14;
      for (const ch of text) w += ch.charCodeAt(0) > 127 ? 9.5 : 6.2;
      return Math.ceil(w);
    };

    const redrawEdges = () => {
      let maxX = 1200, maxY = 760;
      for (const box of layoutPos.values()) {
        if (box.x + box.w + 160 > maxX) maxX = box.x + box.w + 160;
        if (box.y + box.h + 160 > maxY) maxY = box.y + box.h + 160;
      }
      svgEdges.setAttribute('viewBox', `0 0 ${maxX} ${maxY}`);
      svgEdges.setAttribute('width', String(maxX));
      svgEdges.setAttribute('height', String(maxY));
      svgEdges.replaceChildren();

      for (const e of edgeSpecs) {
        const a = layoutPos.get(e.from);
        const b = layoutPos.get(e.to);
        if (!a || !b) continue;
        const x1 = a.x + a.w;
        const y1 = a.y + a.h / 2;
        const x2 = b.x;
        const y2 = b.y + b.h / 2;
        const dx = Math.max(48, Math.abs(x2 - x1) * 0.46);
        const c1x = x1 + dx;
        const c2x = x2 - dx;
        const d = `M ${x1} ${y1} C ${c1x} ${y1}, ${c2x} ${y2}, ${x2} ${y2}`;
        const cls = e.cls ? ' ' + e.cls : '';
        const isHot = activeChain.has(e.to) || (activeNode && e.from === activeNode.node_id);
        const hotCls = isHot ? ' hot' : '';
        svgEdges.append(
          s('path', { d, class: 'sv-edge-glow' + hotCls + cls }),
          s('path', { d, class: 'sv-edge' + hotCls + cls }),
          s('circle', { cx: x1, cy: y1, r: 3.5, class: 'sv-port' + cls }),
          s('circle', { cx: x2, cy: y2, r: 3.5, class: 'sv-port' + cls }));
        if (e.label) {
          // 3차 베지어 t=0.62 지점에 뱃지 배치 (다수 자식 분기 시 겹침 최소화)
          const t = 0.62, u = 1 - t;
          const mx = u * u * u * x1 + 3 * u * u * t * c1x + 3 * u * t * t * c2x + t * t * t * x2;
          const my = u * u * u * y1 + 3 * u * u * t * y1 + 3 * u * t * t * y2 + t * t * t * y2;
          const bw = measureLabelW(e.label);
          const bh = 18;
          svgEdges.append(
            s('rect', { x: mx - bw / 2, y: my - bh / 2, width: bw, height: bh, rx: 3, class: 'sv-edge-pill' + hotCls + cls }),
            s('text', { x: mx, y: my + 3.5, class: 'sv-edge-lbl' + hotCls + cls, 'text-anchor': 'middle' }, e.label));
        }
      }
    };

    const cardEls = new Map();
    let dragState = null;

    const attachNodeDrag = (el, nodeKey, onClickSelect) => {
      el.addEventListener('mousedown', e => {
        if (e.button !== 0 || e.target.closest('button, input, a')) return;
        e.stopPropagation();
        const box = layoutPos.get(nodeKey);
        if (!box) return;
        dragState = {
          nodeKey,
          el,
          startClientX: e.clientX,
          startClientY: e.clientY,
          origX: box.x,
          origY: box.y,
          moved: false,
          onClickSelect,
        };
      });
    };

    // 루트(부모 세션) 블록
    const rootBox = layoutPos.get('__root__');
    const rootCard = h('div', {
      class: 'sv-node-card sv-root-card',
      'data-node-id': '__root__',
      style: `left:${rootBox.x}px;top:${rootBox.y}px;width:${rootBox.w}px;height:${rootBox.h}px`,
    },
      h('div', { class: 'sv-card-head' },
        h('span', { class: 'sv-root-badge' }, '부모 세션'),
        h('b', {}, S.agent),
        h('span', { style: 'flex:1' }),
        h('span', { class: 'sv-drag-hint' }, '드래그 이동')),
      h('div', { class: 'sv-card-title', title: S.title || S.session_id }, clip(S.title || S.session_id, 54)),
      h('div', { class: 'sv-card-sub' }, `${ORCH_SRC_LABEL[S.source] || S.source} · ${short(S.parent_model || '-', 24)}`),
      h('div', { class: 'sv-card-foot' },
        h('span', {}, `직속 ${curTree.roots.length}`),
        curTree.nestedCount ? h('span', { class: 'sv-foot-hi' }, `중첩 ${curTree.nestedCount}`) : null,
        h('span', {}, `보고 ${events.length}`),
        h('span', { style: 'flex:1' }),
        h('span', { class: 'mono' }, short(S.session_id, 10))));
    attachNodeDrag(rootCard, '__root__', null);
    cardEls.set('__root__', rootCard);

    // 하위 에이전트 노드 블록들
    const childCards = curTree.ordered.map(m => {
      const n = m.node;
      const box = layoutPos.get(n.node_id);
      const on = n.node_id === st.node;
      const isAcp = n.kind === 'acp_exec' || n.kind === 'acp_session';
      const stInfo = svNodeState(n);
      const preview = (on && curTui && curTui.node.node_id === n.node_id && curTui.steps?.length)
        ? (() => {
            const last = curTui.steps[curTui.steps.length - 1];
            return last.kind === 'tool_call' ? `$ ${clip(last.command, 46)}` : clip(last.text || last.title, 54);
          })()
        : (n.tools?.length ? `$ ${n.tools.slice(0, 4).join(', ')}` : clip(n.reply || n.error || n.prompt || '실행 기록', 54));

      const cardEl = h('div', {
        class: 'sv-node-card sv-term-tile' + (on ? ' on' : '') + (isAcp ? ' acp' : '') + (stInfo.key === 'attn' ? ' attn' : '') + (n.status === 'failed' ? ' fail' : ''),
        'data-node-id': n.node_id,
        'data-tree-path': m.treePath,
        'data-ch': n.label,
        'data-state': stInfo.key,
        style: `left:${box.x}px;top:${box.y}px;width:${box.w}px;height:${box.h}px`,
      },
        h('div', { class: 'sv-card-head' },
          h('span', { class: 'sv-led ' + stInfo.key, title: stInfo.label }),
          h('span', { class: 'sv-orange-badge' + (isAcp ? ' acp' : '') }, m.treePath),
          h('span', { class: 'sv-tile-role', title: nodeDisplayTitle(n) }, short(nodeDisplayTitle(n), 18)),
          h('span', { style: 'flex:1' }),
          h('span', { class: 'sv-state-tag ' + stInfo.key }, stInfo.label)),
        h('div', { class: 'sv-card-title', title: n.task || '' }, clip(n.task || '(과제 없음)', 48)),
        h('div', { class: 'sv-code-line' }, preview),
        h('div', { class: 'sv-card-foot' },
          h('span', {}, `도구 ${n.tool_calls || 0}`),
          h('span', {}, `보고 ${n.report_count || 0}`),
          m.children.length ? h('span', { class: 'sv-foot-hi' }, `하위 ${m.children.length}`) : null,
          h('span', { style: 'flex:1' }),
          h('span', { class: 'mono muted' }, n.label)));

      attachNodeDrag(cardEl, n.node_id, () => selectNode(n.node_id, false));
      cardEls.set(n.node_id, cardEl);
      return cardEl;
    });

    redrawEdges();

    // 우측 도킹 상세 TUI 패널 (접기/펼치기 지원)
    const activeSteps = (curTui && activeNode && curTui.node.node_id === activeNode.node_id) ? (curTui.steps || []) : [];
    const activeState = activeNode ? svNodeState(activeNode) : { key: 'wait', label: '완료' };
    const inspectorDrawer = (activeNode && inspectorOpen) ? h('div', { class: 'sv-inspector' },
      h('div', { class: 'sv-win-head' },
        h('span', { class: 'sv-led ' + activeState.key }),
        h('span', { class: 'sv-orange-badge' }, activeMeta ? activeMeta.treePath : activeNode.label),
        h('b', {}, `${short(nodeDisplayTitle(activeNode), 16)} — ${clip(activeNode.task, 22)}`),
        h('span', { style: 'flex:1' }),
        h('button', { class: 'sv-tiny-btn', onclick: () => { st.viewMode = 'split'; syncUrl(); drawBoard(); renderTui(); } }, '분할 뷰'),
        h('button', { class: 'sv-tiny-btn', onclick: () => { inspectorOpen = false; drawBoard(); } }, '닫기')),
      h('div', { class: 'sv-insp-body' },
        !activeSteps.length ? h('div', { class: 'tui-empty' }, '노드 클릭 시 상세 실행 기록 표시') : activeSteps.slice(-18).map((s0, idx) => h('div', { class: 'sv-insp-step' },
          h('div', { class: 'sv-insp-meta' }, `#${idx + 1} · ${s0.tool || s0.title || s0.kind} · ${fT(s0.at, false)}`),
          h('pre', {}, s0.kind === 'tool_call' ? `$ ${clip(s0.command, 160)}\n${clip(s0.output || '', 240)}` : clip(s0.text || '', 280)))))) : null;

    // 팬/줌 평면
    const plane = h('div', {
      class: 'sv-plane',
      style: `transform: translate(${boardTransform.x}px, ${boardTransform.y}px) scale(${boardTransform.scale})`,
    }, svgEdges, rootCard, ...childCards);

    const zoomLabel = h('span', { class: 'mono' }, `${Math.round(boardTransform.scale * 100)}%`);
    const applyTransform = () => {
      plane.style.transform = `translate(${boardTransform.x}px, ${boardTransform.y}px) scale(${boardTransform.scale})`;
      zoomLabel.textContent = `${Math.round(boardTransform.scale * 100)}%`;
    };

    const viewport = h('div', { class: 'sv-viewport' });

    const fitBoard = () => {
      let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
      for (const box of layoutPos.values()) {
        if (box.x < minX) minX = box.x;
        if (box.y < minY) minY = box.y;
        if (box.x + box.w > maxX) maxX = box.x + box.w;
        if (box.y + box.h > maxY) maxY = box.y + box.h;
      }
      const vw = Math.max(480, (viewport.clientWidth || 1100) - (inspectorOpen && activeNode ? 344 : 32));
      const vh = Math.max(360, (viewport.clientHeight || 780) - 56);
      const bw = Math.max(200, maxX - minX + 64);
      const bh = Math.max(160, maxY - minY + 64);
      const sc = Math.max(0.32, Math.min(1.05, Math.min(vw / bw, vh / bh)));
      boardTransform.scale = sc;
      boardTransform.x = Math.round(24 - minX * sc + Math.max(0, (vw - bw * sc) / 2));
      boardTransform.y = Math.round(16 - minY * sc + Math.max(0, (vh - bh * sc) / 2));
      applyTransform();
    };

    const resetLayout = () => {
      customPos.clear();
      const fresh = computeTreeLayout(curTree);
      for (const [k, box] of fresh.entries()) {
        layoutPos.set(k, box);
        const el = cardEls.get(k);
        if (el) {
          el.style.left = `${box.x}px`;
          el.style.top = `${box.y}px`;
        }
      }
      redrawEdges();
      fitBoard();
      toast('트리 자동 정렬 완료');
    };

    viewport.append(
      h('div', { class: 'sv-toolbar sv-hud' },
        h('span', { class: 'sv-brand-tag' }, '트리 보드'),
        h('span', { class: 'sv-hud-sep' }),
        h('span', { class: 'sv-hud-stat' }, h('span', { class: 'sv-led work' }), `작업중 ${stateCounts.work}`),
        h('span', { class: 'sv-hud-stat' }, h('span', { class: 'sv-led wait' }), `완료 ${stateCounts.wait}`),
        h('span', { class: 'sv-hud-stat' }, h('span', { class: 'sv-led attn' }), `실패 ${stateCounts.attn}`),
        h('span', { class: 'sv-hud-sep' }),
        h('span', { class: 'mono muted' }, `${S.agent} · 하위 ${nodes.length}개 · 깊이 ${curTree.maxDepth || 1}`),
        h('span', { style: 'flex:1' }),
        h('button', { class: 'sv-tiny-btn', onclick: resetLayout }, '자동 정렬'),
        h('button', { class: 'sv-tiny-btn', onclick: fitBoard }, '화면 맞춤'),
        h('button', { class: 'sv-tiny-btn', onclick: () => { boardTransform.scale = Math.max(0.28, boardTransform.scale - 0.12); applyTransform(); } }, '축소 -'),
        zoomLabel,
        h('button', { class: 'sv-tiny-btn', onclick: () => { boardTransform.scale = Math.min(1.6, boardTransform.scale + 0.12); applyTransform(); } }, '확대 +'),
        h('button', { class: 'sv-tiny-btn' + (inspectorOpen ? ' on' : ''), onclick: () => { inspectorOpen = !inspectorOpen; drawBoard(); } }, inspectorOpen ? 'TUI 숨김' : 'TUI 표시'),
        h('button', { class: 'sv-tiny-btn', onclick: () => { viewport.classList.toggle('sv-fullscreen'); setTimeout(fitBoard, 30); } }, '전체 화면')),
      plane,
      inspectorDrawer);

    // 캔버스 팬 + 개별 블록 드래그 이동 (AbortController로 리스너 누적 방지)
    boardAbort = new AbortController();
    const sig = { signal: boardAbort.signal };
    let panning = false, panStartX = 0, panStartY = 0, panTimer = null;
    const pulsePanning = () => {
      viewport.classList.add('panning');
      clearTimeout(panTimer);
      panTimer = setTimeout(() => { if (!panning) viewport.classList.remove('panning'); }, 220);
    };

    viewport.addEventListener('mousedown', e => {
      if (e.button !== 0) return;
      if (e.target.closest('.sv-node-card, .sv-inspector, .sv-toolbar, button, input')) return;
      panning = true;
      viewport.classList.add('panning');
      panStartX = e.clientX - boardTransform.x;
      panStartY = e.clientY - boardTransform.y;
    }, sig);

    window.addEventListener('mousemove', e => {
      if (dragState) {
        const dx = e.clientX - dragState.startClientX;
        const dy = e.clientY - dragState.startClientY;
        if (!dragState.moved && Math.hypot(dx, dy) >= 4) {
          dragState.moved = true;
          dragState.el.classList.add('dragging');
        }
        if (dragState.moved) {
          const nx = Math.round(dragState.origX + dx / boardTransform.scale);
          const ny = Math.round(dragState.origY + dy / boardTransform.scale);
          const box = layoutPos.get(dragState.nodeKey);
          box.x = nx;
          box.y = ny;
          customPos.set(dragState.nodeKey, { x: nx, y: ny });
          dragState.el.style.left = `${nx}px`;
          dragState.el.style.top = `${ny}px`;
          redrawEdges();
        }
        return;
      }
      if (!panning) return;
      boardTransform.x = e.clientX - panStartX;
      boardTransform.y = e.clientY - panStartY;
      applyTransform();
    }, sig);

    window.addEventListener('mouseup', () => {
      if (dragState) {
        const ds = dragState;
        dragState = null;
        ds.el.classList.remove('dragging');
        if (!ds.moved && ds.onClickSelect) ds.onClickSelect();
        return;
      }
      if (panning) {
        panning = false;
        viewport.classList.remove('panning');
      }
    }, sig);

    viewport.addEventListener('wheel', e => {
      if (e.target.closest('.sv-insp-body')) return;
      e.preventDefault();
      pulsePanning();
      const rect = viewport.getBoundingClientRect();
      const mx = e.clientX - rect.left;
      const my = e.clientY - rect.top - 32;
      const prev = boardTransform.scale;
      const next = Math.min(1.65, Math.max(0.28, prev + (e.deltaY < 0 ? 0.08 : -0.08)));
      const ratio = next / prev;
      boardTransform.x = Math.round(mx - (mx - boardTransform.x) * ratio);
      boardTransform.y = Math.round(my - (my - boardTransform.y) * ratio);
      boardTransform.scale = next;
      applyTransform();
    }, { passive: false, signal: boardAbort.signal });

    put(boardWrap, viewport);
    if (lastFitKey !== sessKey) {
      lastFitKey = sessKey;
      requestAnimationFrame(fitBoard);
    }
  };

  const selectNode = async (nodeId, scrollTui = false) => {
    if (!curDetail) return;
    st.node = nodeId;
    syncUrl();
    drawTree();
    drawFeed();
    tuiLoading = true;
    renderTui();
    if (st.viewMode === 'board') drawBoard();
    try {
      const S = curDetail.session;
      curTui = await api(`orchestration/nodes/${encodeURIComponent(S.host)}/${encodeURIComponent(S.session_id)}/${encodeURIComponent(nodeId)}/tui`);
    } catch (e) {
      toast('TUI 조회 실패: ' + e.message, true);
    } finally {
      tuiLoading = false;
      renderTui();
      if (st.viewMode === 'board') drawBoard();
      if (scrollTui && st.viewMode !== 'board') tuiPane.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    }
  };

  const drawTree = () => {
    if (!curDetail || !curTree) {
      put(treePane, card('오케스트레이션 트리', h('div', { class: 'empty' }, '세션 없음')));
      return;
    }
    const S = curDetail.session;
    const roots = curTree.roots;

    const renderBranch = (n) => {
      const meta = curTree.metaById.get(n.node_id);
      const kids = meta ? meta.children : [];
      const on = n.node_id === st.node;
      const isAcp = n.kind === 'acp_exec' || n.kind === 'acp_session';
      const isCollapsed = collapsedIds.has(n.node_id);

      return h('li', { class: 'orch-tree-li' },
        h('div', { class: 'orch-tree-row' },
          h('div', {
            class: 'orch-node' + (on ? ' on' : '') + (isAcp ? ' acp' : '') + (n.status === 'failed' ? ' fail' : ''),
            'data-node-id': n.node_id,
            'data-tree-path': meta ? meta.treePath : n.label,
            'data-ch': n.label,
            onclick: () => selectNode(n.node_id),
          },
            h('div', { class: 'orch-node-top' },
              kids.length ? h('button', {
                class: 'orch-fold-btn',
                title: isCollapsed ? '하위 펼치기' : '하위 접기',
                onclick: e => {
                  e.stopPropagation();
                  if (collapsedIds.has(n.node_id)) collapsedIds.delete(n.node_id);
                  else collapsedIds.add(n.node_id);
                  drawTree();
                },
              }, isCollapsed ? '▸' : '▾') : null,
              h('span', { class: 'orch-ch-badge' + (isAcp ? ' acp' : '') }, meta ? meta.treePath : n.label),
              logo(n.agent, AGENT_LOGO, 'users'),
              h('span', { class: 'orch-role' }, nodeDisplayTitle(n)),
              h('span', { class: 'muted' }, '—'),
              h('span', { class: 'orch-task', title: n.task || '' }, clip(n.task || '(과제 없음)', 52)),
              h('span', { style: 'flex:1' }),
              h('span', { class: 'orch-tui-btn' }, 'TUI')),
            h('div', { class: 'orch-node-meta' },
              acpStatus(n.status),
              n.model ? h('span', { class: 'lf-m' }, logo(n.model, MODEL_LOGO, 'models'), h('span', {}, short(n.model, 22))) : null,
              h('span', {}, `도구 ${fN(n.tool_calls)}`),
              h('span', {}, `보고 ${fN(n.report_count)}`),
              n.instruct_count ? h('span', { class: 'tag warn' }, `추가지시 ${fN(n.instruct_count)}`) : null,
              kids.length ? h('span', { class: 'tag blue' }, `하위 ${kids.length}`) : null,
              n.duration_s != null ? h('span', { class: 'muted' }, fSec(n.duration_s)) : null,
              h('span', { class: 'mono muted' }, n.label)))),
        (kids.length && !isCollapsed) ? h('ul', { class: 'orch-tree-ul nested' }, kids.map(renderBranch)) : null);
    };

    const hasNested = curTree.nestedCount > 0;
    const headActions = h('div', { class: 'row-flex' },
      hasNested ? h('button', {
        class: 'btn',
        onclick: () => { collapsedIds.clear(); drawTree(); },
      }, '모두 펼치기') : null,
      hasNested ? h('button', {
        class: 'btn',
        onclick: () => { curTree.ordered.forEach(m => { if (m.children.length) collapsedIds.add(m.node.node_id); }); drawTree(); },
      }, '모두 접기') : null,
      h('button', {
        class: 'btn',
        onclick: () => { st.viewMode = 'board'; lastFitKey = ''; syncUrl(); drawBoard(); },
      }, '트리 보드'));

    const diagram = h('div', { class: 'orch-diagram' },
      h('div', { class: 'orch-root-card' },
        h('div', { class: 'orch-node-top' },
          h('span', { class: 'orch-root-tag' }, '부모'),
          logo(S.agent, AGENT_LOGO, 'users'),
          h('b', {}, S.agent),
          S.parent_model ? h('span', { class: 'lf-m' }, logo(S.parent_model, MODEL_LOGO, 'models'), h('span', {}, S.parent_model)) : null,
          h('span', { class: 'tag' }, ORCH_SRC_LABEL[S.source] || S.source),
          h('span', { style: 'flex:1' }),
          h('span', { class: 'mono muted' }, short(S.session_id, 14))),
        h('div', { class: 'orch-root-title', title: S.title || '' }, clip(S.title || '-', 120)),
        h('div', { class: 'orch-node-meta' },
          h('span', {}, `직속 하위 ${fN(roots.length)}개`),
          curTree.nestedCount ? h('span', { class: 'tag blue' }, `2단계+ 중첩 ${fN(curTree.nestedCount)}개`) : h('span', { class: 'muted' }, '중첩 없음'),
          h('span', {}, `이벤트 ${fN(S.event_count)}건`),
          h('span', { class: 'muted' }, `${fT(S.started_at)} ~ ${fT(S.ended_at)} (${fDur(S.started_at, S.ended_at)})`))),
      h('div', { class: 'orch-tree-scroll' },
        roots.length
          ? h('ul', { class: 'orch-tree-ul root-list' }, roots.map(renderBranch))
          : h('div', { class: 'empty' }, '하위 에이전트 없음')));

    put(treePane, card(
      h('span', {}, '오케스트레이션 트리 ', h('span', { class: 'note' }, `노드 클릭 시 우측 TUI 전환`)),
      diagram,
      headActions,
      false));
  };

  const drawFeed = () => {
    if (!curDetail || !curTree) {
      put(feedBox, card('보고 · 재지시 타임라인', h('div', { class: 'empty' }, '세션 없음')));
      return;
    }
    const events = curDetail.events || [];
    const filtered = events.filter(e => {
      if (st.chFilter && e.node_label !== st.chFilter) return false;
      if (st.evFilter === 'report') return e.kind === 'report' || e.kind === 'acp_reply';
      if (st.evFilter === 'instruct') return e.kind === 'instruct';
      if (st.evFilter === 'acp') return e.kind === 'acp_call' || e.kind === 'acp_reply';
      if (st.evFilter === 'spawn') return e.kind === 'spawn';
      return true;
    });

    const chChips = h('div', { class: 'chips', style: 'margin-bottom:8px' },
      h('span', { class: 'chip' + (!st.chFilter ? ' on' : ''), onclick: () => { st.chFilter = ''; syncUrl(); drawFeed(); } }, '전체 노드', h('b', {}, fN(events.length))),
      ...curTree.ordered.map(m => {
        const n = m.node;
        const cnt = events.filter(e => e.node_label === n.label).length;
        return h('span', {
          class: 'chip' + (st.chFilter === n.label ? ' on' : ''),
          onclick: () => { st.chFilter = st.chFilter === n.label ? '' : n.label; syncUrl(); drawFeed(); if (st.chFilter) selectNode(n.node_id); },
        }, `${m.treePath} · ${short(nodeDisplayTitle(n), 16)}`, h('b', {}, fN(cnt)));
      }));

    const kindSeg = h('div', { class: 'seg' }, [
      ['', '전체 흐름'],
      ['report', '작업 보고 (중간·최종)'],
      ['instruct', '추가 Role·지시 (부모→하위)'],
      ['acp', 'ACP 호출'],
      ['spawn', '작업 분기'],
    ].map(([k, label]) => h('button', {
      class: st.evFilter === k ? 'on' : '',
      onclick: () => { st.evFilter = k; syncUrl(); drawFeed(); },
    }, label)));

    const list = !filtered.length ? h('div', { class: 'empty' }, '조건에 맞는 보고·지시 기록 없음') : h('div', { class: 'orch-feed' },
      filtered.map(e => {
        const [ic, kLabel, tagCls] = ORCH_EV_KIND[e.kind] || ['i-to', e.kind, ''];
        const isActive = e.node_id && e.node_id === st.node;
        const evMeta = (e.node_id && curTree.metaById.get(e.node_id)) || (e.node_label && curTree.metaByLabel.get(e.node_label));
        return h('div', {
          class: 'orch-ev' + (isActive ? ' on' : '') + (e.kind === 'instruct' ? ' instruct' : ''),
          onclick: () => { if (e.node_id) selectNode(e.node_id, true); },
        },
          h('div', { class: 'orch-ev-head' },
            h('span', { class: 'lf-time' }, fT(e.at)),
            h('span', { class: 'tag ' + tagCls }, icon(ic, 'ic'), ' ', kLabel),
            evMeta ? h('span', { class: 'orch-ch-badge' + (e.kind.startsWith('acp') ? ' acp' : '') }, evMeta.treePath) : (e.node_label ? h('span', { class: 'orch-ch-badge' }, e.node_label) : null),
            h('span', { class: 'orch-ev-flow' }, h('b', {}, e.from_actor), icon('i-to', 'ic lf-to'), h('b', {}, e.to_actor)),
            e.role ? h('span', { class: 'tag' }, `Role: ${e.role}`) : null,
            h('span', { class: 'orch-ev-sum' }, e.summary || ''),
            h('span', { style: 'flex:1' }),
            e.node_id ? h('span', { class: 'note' }, '클릭 시 TUI 보기') : null),
          e.content ? h('div', { class: 'orch-ev-body' }, longText(e.content, 'orch-ev-text', 420)) : null);
      }));

    put(feedBox, card(
      '중간 보고 · 재지시 타임라인',
      h('div', {}, chChips, list),
      kindSeg,
      false));
  };

  const loadSessionDetail = async (host, sid, keepNode = false) => {
    st.host = host;
    st.sid = sid;
    curDetail = await api(`orchestration/sessions/${encodeURIComponent(host)}/${encodeURIComponent(sid)}`);
    curTree = buildOrchTree(curDetail.nodes || []);
    const nodes = curDetail.nodes || [];
    if (!keepNode || !nodes.some(n => n.node_id === st.node)) {
      st.node = curTree.ordered[0]?.node.node_id || nodes[0]?.node_id || '';
    }
    syncUrl();
    drawTree();
    drawFeed();
    drawBoard();
    if (st.node) {
      await selectNode(st.node, false);
    } else {
      curTui = null;
      renderTui();
      drawBoard();
    }
  };

  const loadAll = async (preserveTui = false) => {
    syncUrl();
    const [ov, sessList] = await Promise.all([
      api('orchestration/overview' + qs({ hours: st.hours, mode: st.mode, agent: st.agent, source: st.source })),
      api('orchestration/sessions' + qs({ hours: st.hours, mode: st.mode, agent: st.agent, source: st.source, q: st.q, limit: 100 })),
    ]);
    const k = ov.kpi || {};
    put(kpiBox, h('div', { class: 'kpis' },
      kpi('오케스트레이션 세션', fN(k.sessions), `진행 중 ${fN(k.running_sessions)}`),
      kpi('하위 에이전트 (ch)', fN(k.subagents), `2단계+ 중첩 ${fN(k.nested_nodes)}`),
      kpi('중간·최종 작업 보고', fN(k.reports)),
      kpi('추가 Role·과제 지시', fN(k.instructs), '부모 → chN 피드백'),
      kpi('ACP exec 연쇄', fN(k.acp_nodes), '교차 에이전트 호출'),
      kpi('하위 도구 호출', fN(k.tool_calls)),
      kpi('하위 토큰 합계', fN(k.tokens))));

    const rows = sessList.rows || [];
    if (!rows.length) {
      curDetail = null;
      curTui = null;
      put(sessStrip, card('세션 선택', h('div', { class: 'empty' }, st.mode === 'live' ? '선택한 최근 기간 내 오케스트레이션 세션 없음 (아카이빙 모드로 전체 기록 조회 가능)' : '오케스트레이션 세션 없음')));
      drawTree();
      renderTui();
      drawFeed();
      put(sessTableBox);
      return;
    }

    let target = rows.find(r => r.session_id === st.sid && (!st.host || r.host === st.host)) || rows[0];
    st.sid = target.session_id;
    st.host = target.host;

    // 세션 선택 바 (드롭다운 + 빠른 전환 칩)
    const selectEl = h('select', {
      style: 'max-width:520px;font-weight:600',
      onchange: e => {
        const [h0, s0] = e.target.value.split('::');
        st.chFilter = '';
        loadSessionDetail(h0, s0, false).then(() => loadAll(true));
      },
    }, rows.map(r => h('option', {
      value: `${r.host}::${r.session_id}`,
      selected: r.session_id === st.sid && r.host === st.host,
    }, `[${r.agent} · ${r.parent_model || '-'}] 하위 ${r.node_count}개 · 보고 ${r.reports}건 — ${clip(r.title || r.session_id, 64)} (${fT(r.ended_at || r.started_at)})`)));

    const quickCards = h('div', { class: 'orch-sess-strip' }, rows.slice(0, 12).map(r => {
      const on = r.session_id === st.sid && r.host === st.host;
      return h('div', {
        class: 'orch-sess-pill' + (on ? ' on' : ''),
        onclick: () => { st.chFilter = ''; loadSessionDetail(r.host, r.session_id, false).then(() => loadAll(true)); },
      },
        h('div', { class: 'row-flex' },
          logo(r.agent, AGENT_LOGO, 'users'),
          h('b', {}, short(r.title || r.session_id, 26)),
          h('span', { class: 'tag blue' }, `ch ${r.node_count}`),
          r.instructs > 0 ? h('span', { class: 'tag warn' }, `재지시 ${r.instructs}`) : null,
          r.acp_count > 0 ? h('span', { class: 'tag good' }, `ACP ${r.acp_count}`) : null),
        h('div', { class: 'note' }, `${r.parent_model || '-'} · 보고 ${r.reports}건 · ${fAgo(r.ended_at || r.started_at)}`));
    }));

    put(sessStrip, card(
      h('div', { class: 'row-flex' }, h('span', {}, '세션 선택'), selectEl),
      quickCards,
      h('span', { class: 'note' }, `총 ${fN(sessList.total)}개 세션`),
      false));

    await loadSessionDetail(target.host, target.session_id, preserveTui);

    // 하단 아카이빙 전체 세션 표
    put(sessTableBox, card(`오케스트레이션 세션 목록 (${fN(rows.length)}건)`, table([
      { label: '마지막 활동', cls: 'nowrap', render: r => h('span', { title: fT(r.ended_at || r.started_at) }, fT(r.ended_at || r.started_at)) },
      { label: '출처', render: r => h('span', { class: 'tag' }, ORCH_SRC_LABEL[r.source] || r.source) },
      { label: '부모 에이전트', render: r => h('span', { class: 'lf-agent' }, logo(r.agent, AGENT_LOGO, 'users'), r.agent) },
      { label: '부모 모델', render: r => h('span', { class: 'lf-m' }, logo(r.parent_model, MODEL_LOGO, 'models'), h('b', {}, r.parent_model || '-')) },
      { label: '세션 제목 · 지시', render: r => clip(r.title || r.session_id, 70) },
      { label: '하위 에이전트 (Role)', render: r => clip(arr(r.roles).slice(0, 6).join(', ') + (arr(r.roles).length > 6 ? ` 외 ${arr(r.roles).length - 6}개` : ''), 80) },
      { label: 'ch 수', num: true, render: r => h('b', {}, fN(r.node_count)) },
      { label: '작업 보고', num: true, render: r => fN(r.reports) },
      { label: '추가 지시', num: true, render: r => r.instructs ? h('span', { class: 'tag warn' }, fN(r.instructs)) : '0' },
      { label: 'ACP 연쇄', num: true, render: r => r.acp_count ? h('span', { class: 'tag blue' }, fN(r.acp_count)) : '0' },
      { label: '도구 호출', num: true, render: r => fN(r.tool_calls) },
      { label: '상태', render: r => acpStatus(r.status) },
    ], rows, {
      onRow: r => {
        st.chFilter = '';
        loadSessionDetail(r.host, r.session_id, false).then(() => {
          loadAll(true);
          mainSplit.scrollIntoView({ behavior: 'smooth', block: 'start' });
        });
      },
      empty: '오케스트레이션 세션 없음',
    }), null, true));
  };

  const viewSeg = h('div', { class: 'seg' }, [
    ['split', '트리 · TUI'],
    ['board', '트리 보드'],
  ].map(([v, label]) => h('button', {
    class: st.viewMode === v ? 'on' : '',
    onclick: e => { st.viewMode = v; if (v === 'board') lastFitKey = ''; segOn(e); syncUrl(); drawBoard(); renderTui(); },
  }, label)));

  const modeSeg = h('div', { class: 'seg' }, [
    ['archive', '아카이빙 (전체 기록)'],
    ['live', '실시간 · 최근'],
  ].map(([m, label]) => h('button', {
    class: st.mode === m ? 'on' : '',
    onclick: e => { st.mode = m; segOn(e); loadAll(false); },
  }, label)));

  const arm = () => {
    clearInterval(refreshTimer);
    if (st.auto) {
      refreshTimer = setInterval(() => {
        if (canAutoPoll() && $('#drawer').classList.contains('hidden')) loadAll(true).catch(() => { });
      }, 10000);
    }
  };

  put(view,
    pageHead('오케스트레이션 모니터링', '부모 세션 → 하위 에이전트 계층 트리 · 클릭형 TUI 실행 창 · 드래그 가능한 트리 보드 · 보고 및 재지시 흐름', [
      viewSeg,
      modeSeg,
      rangeSel(st.hours, v => { st.hours = v; st.mode = 'live'; loadAll(false); }),
      sel('출처', [['claude', 'Claude 하위 에이전트'], ['acp', 'ACP (acpx)'], ['hermes', 'Hermes 위임'], ['litellm', '게이트웨이 도구']], st.source, v => { st.source = v; loadAll(false); }),
      search(st.q, '세션·부모 모델·Role·Task 검색', v => { st.q = v; loadAll(false); }),
      h('label', {}, h('input', { type: 'checkbox', checked: st.auto, onchange: e => { st.auto = e.target.checked; syncUrl(); arm(); } }), '10초 자동 갱신'),
      h('button', { class: 'btn', onclick: () => loadAll(true) }, '새로 고침'),
    ]),
    kpiBox,
    sessStrip,
    boardWrap,
    mainSplit,
    feedBox,
    sessTableBox);

  await loadAll(false);
  arm();
};

// ------------------------------------------------------------ 도구 호출 분석
ROUTES.activity = async (view, _, params) => {
  const st = { hours: params.hours || '168', alias: params.alias || '', tab: params.tab || 'category' };
  const f = await filtersData();
  const body = h('div');
  const go = (q) => { location.hash = '#/tools' + qs({ hours: st.hours, alias: st.alias, ...q }); };
  const load = async () => {
    setParams(st);
    if (st.tab === 'rules') { put(body, await categoriesView()); return; }
    const d = await api('activity' + qs({ hours: st.hours, alias: st.alias }));
    const k = d.kpi;
    const tabs = {
      category: () => rankTable(d.by_category, [
        { label: '분류', render: r => h('b', {}, r.label) }, { label: '종류', render: r => r.kind === 'agent' ? h('span', { class: 'tag blue' }, '에이전트 호출') : h('span', { class: 'tag' }, '도구 호출') },
        { label: '호출 수', render: r => rankBar(r.n, d.by_category[0]?.n) }, { label: '도구 종류', num: true, render: r => fN(r.tools) },
        { label: '세션', num: true, render: r => fN(r.sessions) }, { label: '실패율', num: true, render: r => failRate(r.fail, r.n) },
        { label: '위험', num: true, render: r => fN(r.risky) }, { label: '마지막', render: r => fAgo(r.last) }],
        { onRow: r => go({ category: r.category }) }),
      tool: () => rankTable(d.by_tool, [
        { label: '도구', render: r => h('b', {}, r.tool_name) }, { label: '분류', render: catTag },
        { label: '호출 수', render: r => rankBar(r.n, d.by_tool[0]?.n) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '에이전트', render: r => agentsCell(r.agents) }, { label: '실패율', num: true, render: r => failRate(r.fail, r.n) },
        { label: '결과 없음', num: true, render: r => fN(r.no_output) }, { label: '평균 출력', num: true, render: r => r.avg_output != null ? fN(r.avg_output) + '자' : '-' },
        { label: '마지막', render: r => fAgo(r.last) }], { onRow: r => go({ tool: r.tool_name }) }),
      program: () => rankTable(d.by_program, [
        { label: '명령', cls: 'mono', render: r => h('b', {}, r.program) }, { label: '실행 단계 수', render: r => rankBar(r.n, d.by_program[0]?.n) },
        { label: '포함 호출', num: true, render: r => fN(r.calls) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '에이전트', render: r => agentsCell(r.agents) }, { label: '실패율(호출 기준)', num: true, render: r => failRate(r.fail, r.calls) },
        { label: '마지막', render: r => fAgo(r.last) }], { onRow: r => go({ program: r.program }) }),
      sub: () => rankTable(d.by_subcommand, [
        { label: '명령 + 하위 명령', cls: 'mono', render: r => h('b', {}, r.command) }, { label: '실행 단계 수', render: r => rankBar(r.n, d.by_subcommand[0]?.n) },
        { label: '포함 호출', num: true, render: r => fN(r.calls) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '에이전트', render: r => agentsCell(r.agents) }, { label: '실패율(호출 기준)', num: true, render: r => failRate(r.fail, r.calls) },
        { label: '마지막', render: r => fAgo(r.last) }], { onRow: r => go({ program: r.command }) }),
      agent: () => rankTable(d.by_agent, [
        { label: '에이전트(키)', render: r => h('b', {}, r.agent) }, { label: '호출 수', render: r => rankBar(r.n, d.by_agent[0]?.n) },
        { label: '에이전트 호출', num: true, render: r => fN(r.agent_calls) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '도구 종류', num: true, render: r => fN(r.tools) }, { label: '실패율', num: true, render: r => failRate(r.fail, r.n) },
        { label: '분류 구성', render: r => Object.entries(r.mix || {}).sort((a, b) => b[1] - a[1]).map(([c, n]) => h('span', { class: 'tag', style: 'margin-right:4px' }, `${CAT_LABEL[c] || c} ${fN(n)}`)) }],
        { onRow: r => go({ alias: r.agent === '(키 없음)' ? '' : r.agent }) }),
    };
    put(body,
      h('div', { class: 'kpis' }, kpi('전체 호출', fN(k.calls), `세션 ${fN(k.sessions)} · 에이전트 ${fN(k.agents)}`),
        kpi('도구 호출', fN(k.tool_calls)), kpi('에이전트 호출', fN(k.agent_calls), h('a', { href: '#/agents' }, '내역')),
        kpi('셸 실행 단계', fN(k.shell_steps), '&&·|·; 로 나눈 단계'), kpi('실패', fN(k.failures), '종료 코드≠0 또는 오류 결과'),
        kpi('설치·다운로드', fN(k.installs), h('a', { href: '#/installs' }, '내역')), kpi('위험 감지', fN(k.risky))),
      card('분류별 호출 추이', stackedBars(d.series, { bucket: d.bucket, buckets: d.buckets, t0: d.t0, t1: d.t1, scope: 'category' })),
      h('div', { class: 'card' }, h('div', { class: 'card-head' }, h('div', { class: 'card-title' }, {
        category: '분류별 순위', tool: '도구별 순위', program: '명령 프로그램별 순위', sub: '명령 + 하위 명령 순위', agent: '에이전트별 순위' }[st.tab]),
        h('span', { class: 'note' }, '순위 기준: 호출 수. 행 선택 시 해당 조건의 도구 호출 목록')), (tabs[st.tab] || tabs.category)()));
  };
  const seg = h('div', { class: 'seg' }, [['category', '분류'], ['tool', '도구'], ['program', '명령'], ['sub', '명령 + 하위 명령'], ['agent', '에이전트'], ['rules', '분류 기준']].map(([k, t]) =>
    h('button', { class: st.tab === k ? 'on' : '', onclick: e => { st.tab = k; segOn(e); load(); } }, t)));
  put(view, pageHead('도구 호출 분석', '모델이 요청한 도구 실행을 분류·도구·셸 명령·에이전트 기준으로 순위화. 에이전트 호출(하위 에이전트 위임)은 도구 호출과 별도 집계'),
    h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; load(); }), sel('에이전트', f.aliases, st.alias, v => { st.alias = v; load(); }), seg),
    body);
  await load();
};

async function categoriesView() {
  const d = await api('tool-categories');
  const edit = (r = {}) => {
    const pri = h('input', { type: 'number', value: r.priority ?? 100 }), pat = h('input', { type: 'text', class: 'mono', value: r.pattern || '' });
    const cat = h('input', { type: 'text', value: r.category || '' }), label = h('input', { type: 'text', value: r.label || '' });
    const kind = sel(null, [['tool', '도구 호출'], ['agent', '에이전트 호출']], r.kind || 'tool', () => { }, { all: null });
    const en = h('input', { type: 'checkbox', checked: r.enabled ?? true });
    openModal(r.id ? '분류 기준 수정' : '분류 기준 추가', [field('우선순위', pri, '작은 숫자부터 먼저 일치'), field('도구 이름 정규식', pat, '전체 일치, 대소문자 무시'),
      field('분류 코드', cat, 'shell·read·edit·search·web·plan·mcp·agent 또는 새 코드'), field('표시 이름', label), field('종류', kind), h('label', { class: 'row-flex' }, en, '사용')],
      [h('button', { class: 'btn', onclick: closeModal }, '취소'), h('button', { class: 'btn primary', onclick: async () => {
        const body = { priority: Number(pri.value), pattern: pat.value, category: cat.value.trim(), label: label.value.trim(), kind: kind.value, enabled: en.checked };
        try { await api(r.id ? 'tool-categories/' + r.id : 'tool-categories', { method: r.id ? 'PATCH' : 'POST', body }); closeModal(); toast('저장 완료'); route(); }
        catch (e) { toast(e.message, true); }
      } }, '저장')]);
  };
  return h('div', {},
    h('div', { class: 'filters' }, h('button', { class: 'btn primary', disabled: !ME.admin, onclick: () => edit() }, '분류 기준 추가'),
      h('span', { class: 'note' }, '도구 이름으로 분류 결정. 변경 시 전체 도구 호출 재분류·셸 명령 재분해')),
    card('분류 기준', table([{ label: '우선순위', num: true, key: 'priority' }, { label: '도구 이름 정규식', cls: 'cmd', key: 'pattern' },
      { label: '분류', render: r => h('span', {}, h('b', {}, r.label), ' ', h('span', { class: 'muted' }, r.category)) },
      { label: '종류', render: r => r.kind === 'agent' ? h('span', { class: 'tag blue' }, '에이전트 호출') : h('span', { class: 'tag' }, '도구 호출') },
      { label: '사용', render: r => r.enabled ? '사용' : h('span', { class: 'muted' }, '중지') }, { label: '해당 호출', num: true, render: r => fN(r.calls) },
      { label: '수정', render: r => `${r.updated_by} · ${fT(r.updated_at)}` },
      { label: '', render: r => h('div', { class: 'row-flex' }, h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => edit(r) }, '수정'),
        h('button', { class: 'btn small danger', disabled: !ME.admin, onclick: () => confirmBox('분류 기준 삭제', `"${r.label}" 기준 삭제`, '삭제', async () => {
          try { await api('tool-categories/' + r.id, { method: 'DELETE' }); toast('삭제 완료'); route(); } catch (e) { toast(e.message, true); } }) }, '삭제')) }],
      d.rows), null, true),
    card('미분류 도구(기타)', table([{ label: '도구 이름', key: 'tool_name' }, { label: '호출 수', num: true, render: r => fN(r.n) }], d.unmatched, { empty: '미분류 도구 없음' }), null, true));
}

// ------------------------------------------------------------ 에이전트 호출
ROUTES.agents = async (view, _, params) => {
  const st = { hours: params.hours || '720', alias: params.alias || '' };
  const f = await filtersData();
  const body = h('div');
  const load = async () => {
    setParams(st);
    const [d, cats] = await Promise.all([api('agent-calls' + qs(st)), api('tool-categories')]);
    const agentPatterns = cats.rows.filter(r => r.kind === 'agent' && r.enabled).map(r => r.pattern);
    put(body,
      h('div', { class: 'kpis' }, kpi('에이전트 호출', fN(d.kpi.calls), d.kpi.calls > d.kpi.listed ? `목록은 최근 ${fN(d.kpi.listed)}건` : null),
        kpi('하위 에이전트 종류', fN(d.kpi.subagents)), kpi('호출한 세션', fN(d.kpi.sessions))),
      card('하위 에이전트 순위', rankTable(d.ranking, [{ label: '도구', key: 'tool_name' }, { label: '하위 에이전트', render: r => h('b', {}, r.subagent) },
        { label: '호출 수', render: r => rankBar(r.n, d.ranking[0]?.n) }, { label: '세션', num: true, render: r => fN(r.sessions) },
        { label: '호출한 에이전트', render: r => agentsCell(r.agents) }, { label: '마지막', render: r => fAgo(r.last) }],
        { empty: '에이전트 호출 기록 없음' }), null, true),
      card('호출 내역', table([{ label: '시각', cls: 'nowrap', render: r => fT(r.called_at) }, { label: '에이전트', key: 'key_alias' },
        { label: '도구', key: 'tool_name' }, { label: '하위 에이전트', render: r => h('b', {}, String(r.subagent)) },
        { label: '지시', cls: 'cmd', render: r => clip(r.instruction || r.command, 300) }, { label: '결과', render: exitTag },
        { label: '결과 길이', num: true, render: r => r.output_len != null ? fN(r.output_len) + '자' : '-' },
        { label: '세션', cls: 'mono nowrap', render: r => r.session_id ? h('a', { href: '#/sessions/' + encodeURIComponent(r.session_id) }, short(r.session_id, 10)) : '-' }],
        d.rows, { onRow: r => openToolCall(r.fmt, r.call_id), empty: '에이전트 호출 기록 없음' }), null, true),
      h('div', { class: 'note' }, '에이전트 호출 판정 도구 이름: ', agentPatterns.map(p => h('code', { style: 'margin-right:8px' }, p)), ' · ', h('a', { href: '#/activity?tab=rules' }, '분류 기준 수정')));
  };
  put(view, pageHead('에이전트 호출', '에이전트가 다른(하위) 에이전트에게 작업을 맡긴 호출. 일반 도구 호출과 분리 집계'),
    h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; load(); }), sel('에이전트', f.aliases, st.alias, v => { st.alias = v; load(); })), body);
  await load();
};

// ------------------------------------------------------------ 설치·다운로드
ROUTES.installs = async (view, _, params) => {
  const st = { hours: params.hours || '2160', alias: params.alias || '', manager: params.manager || '', action: params.action || '', q: params.q || '', tab: params.tab || 'pkg', offset: 0, limit: 50 };
  const f = await filtersData();
  const body = h('div'), chips = h('div', { class: 'chips' });
  const ACT = { install: '설치', download: '다운로드', clone: '저장소 복제', pull: '이미지·모델 받기', run: '즉시 실행(npx 등)' };
  const resTag = r => !r.has_output ? h('span', { class: 'tag gray' }, '결과 없음') : (r.is_error || (r.exit_code ?? 0) !== 0) ? h('span', { class: 'tag critical' }, `실패 ${r.exit_code ?? ''}`) : h('span', { class: 'tag good' }, '성공');
  const load = async () => {
    setParams({ ...st, offset: '', limit: '' });
    const d = await api('installs' + qs(st));
    put(chips, h('span', { class: 'chip' + (st.manager ? '' : ' on'), onclick: () => { st.manager = ''; st.offset = 0; load(); } }, '전체', h('b', {}, fN(d.kpi.events))),
      ...d.by_manager.map(m => h('span', { class: 'chip' + (st.manager === m.manager ? ' on' : ''), onclick: () => { st.manager = m.manager; st.offset = 0; load(); } }, m.manager, h('b', {}, fN(m.n)))));
    const k = d.kpi;
    put(body,
      h('div', { class: 'kpis' }, kpi('설치·다운로드', fN(k.events)), kpi('고유 항목', fN(k.packages)), kpi('도구 종류', fN(k.managers)),
        kpi('실패', fN(k.fail)), kpi('세션', fN(k.sessions))),
      chips,
      st.tab === 'pkg'
        ? card(`항목별 순위 (고유 항목 ${fN(d.ranking.length)}개 · 실행 ${fN(k.events)}건)`, h('div', {}, rankTable(d.ranking.slice(st.offset, st.offset + st.limit), [{ label: '도구', render: r => h('span', { class: 'tag' }, r.manager) },
            { label: '패키지·대상', cls: 'cmd', render: r => h('b', {}, r.package) }, { label: '버전', render: r => arr(r.versions).join(', ') },
            { label: '동작', render: r => arr(r.actions).map(a => ACT[a] || a).join(', ') }, { label: '범위', render: r => arr(r.scopes).join(', ') },
            { label: '횟수', render: r => rankBar(r.n, d.ranking[0]?.n) }, { label: '결과', render: r => h('span', {}, h('span', { class: 'tag good' }, `성공 ${r.ok}`), ' ', r.fail ? h('span', { class: 'tag critical' }, `실패 ${r.fail}`) : null) },
            { label: '에이전트', render: r => agentsCell(r.agents) }, { label: '세션', num: true, render: r => fN(r.sessions) },
            { label: '처음', render: r => fT(r.first) }, { label: '마지막', render: r => fAgo(r.last) }],
            { onRow: r => { st.tab = 'log'; st.q = r.package; st.manager = r.manager; location.hash = '#/installs' + qs({ ...st, offset: '', limit: '' }); }, empty: '설치·다운로드 기록 없음', rankBase: st.offset }),
            pager(d.ranking.length, st, load)), null, true)
        : card(`실행 내역 (${fN(d.total)}건)`, h('div', {}, table([{ label: '시각', cls: 'nowrap', render: r => fT(r.called_at) }, { label: '에이전트', key: 'key_alias' },
            { label: '도구', render: r => h('span', { class: 'tag' }, r.manager) }, { label: '동작', render: r => ACT[r.action] || r.action },
            { label: '패키지·대상', cls: 'cmd', render: r => h('b', {}, r.package) }, { label: '버전', key: 'version' }, { label: '범위', key: 'scope' },
            { label: '명령 단계', cls: 'cmd', render: r => clip(r.segment, 200) }, { label: '위치', render: r => clip(r.workdir, 30) }, { label: '결과', render: resTag }],
            d.rows, { onRow: r => openToolCall(r.fmt, r.call_id), empty: '설치·다운로드 기록 없음' }), pager(d.total, st, load)), null, true),
      h('div', { class: 'note' }, '추출 대상: pip·uv·pipx·poetry·conda 설치, npm·pnpm·yarn·bun 설치, npx·uvx 즉시 실행, apt·dnf·apk·brew·snap·cargo·go·gem 설치, docker·ollama pull, Hugging Face 다운로드, git clone, curl(-o/-O)·wget 파일 다운로드. 결과는 해당 명령 전체의 종료 코드 기준'));
  };
  const seg = h('div', { class: 'seg' }, [['pkg', '항목별'], ['log', '실행 내역']].map(([k, t]) => h('button', { class: st.tab === k ? 'on' : '', onclick: e => { st.tab = k; st.offset = 0; segOn(e); load(); } }, t)));
  put(view, pageHead('설치·다운로드', '에이전트가 셸 명령으로 설치·다운로드한 패키지·이미지·저장소·파일'),
    h('div', { class: 'filters' }, rangeSel(st.hours, v => { st.hours = v; st.offset = 0; load(); }), sel('에이전트', f.aliases, st.alias, v => { st.alias = v; st.offset = 0; load(); }),
      sel('동작', Object.entries(ACT), st.action, v => { st.action = v; st.offset = 0; load(); }), search(st.q, '패키지·명령 검색', v => { st.q = v; st.offset = 0; load(); }), seg),
    body);
  await load();
};

// ------------------------------------------------------------ 모델 사용량
const SRC_COLOR = { 'claude-api': 'var(--s1)', 'orca-router': 'var(--s2)', 'google-gemini': 'var(--s3)', 'auto-router': 'var(--s4)' };
function srcTag(id, sources) {
  if (!id) return h('span', { class: 'tag gray' }, '미분류');
  const s0 = (sources || []).find(x => x.id === id);
  return h('span', { class: 'tag' }, h('span', { class: 'dot', style: `background:${SRC_COLOR[id] || 'var(--s-other)'}` }), s0 ? s0.name : id);
}
ROUTES['model-usage'] = async (view, _, params) => {
  const st = { days: params.days || '30', metric: params.metric || 'tokens' };
  const body = h('div');
  const MET = { tokens: ['토큰', fN], n: ['요청', fN], spend: ['비용', fUSD] };
  const load = async () => {
    setParams(st);
    const d = await api('model-usage' + qs({ days: st.days }));
    const [mLabel, mFmt] = MET[st.metric];
    const rows = [...d.ranking].sort((a, b) => Number(b[st.metric]) - Number(a[st.metric]));
    const srcRows = [...d.by_source].sort((a, b) => Number(b[st.metric]) - Number(a[st.metric]));
    put(body,
      card(`일별 ${mLabel} (모델별)`, stackedBars(d.daily, { x: 'd', g: 'g', y: st.metric, bucket: 'day', buckets: d.buckets, t0: d.t0, t1: d.t1, scope: 'model', fmtY: mFmt })),
      card(`모델 순위 (${mLabel} 기준)`, rankTable(rows, [
        { label: '모델', cls: 'nowrap', render: r => h('b', {}, r.model) }, { label: '출처', cls: 'nowrap', render: r => srcTag(r.source, d.sources) },
        { label: mLabel, render: r => st.metric === 'spend' ? h('b', {}, fUSD(r.spend)) : rankBar(Number(r[st.metric]), Number(rows[0]?.[st.metric])) },
        { label: '요청', num: true, render: r => fN(r.n) }, { label: '입력 토큰', num: true, render: r => fN(r.prompt_tokens) },
        { label: '출력 토큰', num: true, render: r => fN(r.completion_tokens) }, { label: '비용', num: true, render: r => fUSD(r.spend) },
        { label: '세션', num: true, render: r => fN(r.sessions) }, { label: '에이전트', render: r => agentsCell(r.agents) },
        { label: '실패율', num: true, render: r => failRate(r.fail, r.n) }, { label: '폴백 응답', num: true, render: r => r.via_fallback ? fN(r.via_fallback) : '-' },
        { label: '중앙 응답', num: true, render: r => fSec(r.p50) }, { label: '마지막', render: r => fAgo(r.last) }],
        { onRow: r => location.hash = '#/requests' + qs({ hours: String(st.days * 24), model: '', q: r.model }) }), null, true),
      card('출처별 합계', table([{ label: '출처', render: r => srcTag(r.source, d.sources) }, { label: '모델 수', num: true, render: r => fN(r.models) },
        { label: '요청', num: true, render: r => fN(r.n) }, { label: '토큰', num: true, render: r => fN(r.tokens) }, { label: '비용', num: true, render: r => fUSD(r.spend) },
        { label: '실패율', num: true, render: r => failRate(r.fail, r.n) }], srcRows), h('a', { href: '#/sources' }, '모델 출처'), true));
  };
  put(view, pageHead('모델 사용량', 'LiteLLM 모델 그룹 기준 토큰·요청·비용 순위'),
    h('div', { class: 'filters' }, sel('기간', [['7', '7일'], ['30', '30일'], ['90', '90일']], st.days, v => { st.days = v; load(); }, { all: null }),
      h('div', { class: 'seg' }, Object.entries(MET).map(([k, [t]]) => h('button', { class: st.metric === k ? 'on' : '', onclick: e => { st.metric = k; segOn(e); load(); } }, t)))),
    body);
  await load();
};
ROUTES.usage = (v) => { location.hash = '#/model-usage'; };

// ------------------------------------------------------------ 모델 출처
function fCtx(n) {
  if (n == null) return '-';
  if (n >= 1000000) return (n / 1000000).toFixed(n % 1000000 === 0 ? 0 : 1) + 'M';
  if (n >= 1000) return Math.round(n / 1000) + 'K';
  return fN(n);
}
function fPerM(v) {
  if (v == null) return '-';
  const n = Number(v);
  if (n === 0) return '$0';
  return '$' + (n < 0.01 ? n.toFixed(4) : n < 10 ? n.toFixed(2) : n.toFixed(1));
}
// ------------------------------------------------------------ doksam-ui GroupedPicker 기반 팝오버 선택기
// ui.doksam.com/r/grouped-picker.json 패턴 이식: 검색 + 제공사 필터 + 왼쪽 모델사 세로 레일(건수) + 오른쪽 목록(아이콘·단가 힌트·키보드 탐색·직접 입력) + 하단 선택됨 바
let _gpActive = null;
function closeGroupedPicker() {
  if (!_gpActive) return;
  const cur = _gpActive;
  _gpActive = null;
  cur.cleanup();
  cur.pop.remove();
}
function openGroupedPicker(anchorEl, opts) {
  if (_gpActive && _gpActive.anchor === anchorEl) { closeGroupedPicker(); return; }
  closeGroupedPicker();
  const ALL = '__all__', OTHER = '__other__';
  const maxRendered = opts.maxRendered || 300;
  let items = opts.items || [];
  let groups = opts.groups || [];
  let sources = opts.sources || [];
  let search = '';
  let sourceFilter = opts.initialSource || '';
  let onlyFree = false;
  let group = ALL;
  let active = 0;
  let currentVal = opts.value || '';

  const listId = 'gp-list-' + Math.random().toString(36).slice(2, 8);
  const groupOf = it => it.group || OTHER;
  const labelOf = it => it.label || it.value;

  const pop = h('div', { class: 'gp-pop', role: 'dialog', 'aria-label': opts.ariaLabel || '선택기' });
  const searchIn = h('input', {
    class: 'gp-search', type: 'text', role: 'combobox', autocomplete: 'off', spellcheck: 'false',
    placeholder: opts.searchPlaceholder || '모델·모델사·별칭 검색',
    'aria-controls': listId, 'aria-expanded': 'true', 'aria-autocomplete': 'list',
  });
  const clearBtn = h('button', { type: 'button', class: 'gp-clear hidden', 'aria-label': '검색어 지우기', onclick: () => { search = ''; searchIn.value = ''; active = 0; render(); searchIn.focus(); } }, '×');
  const searchIcon = s('svg', { class: 'gp-search-ic', viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', 'stroke-width': 2 },
    s('circle', { cx: 11, cy: 11, r: 7 }), s('path', { d: 'm20 20-3.5-3.5' }));
  const head = h('div', { class: 'gp-head' }, h('div', { class: 'gp-search-wrap' }, searchIcon, searchIn, clearBtn));

  const subbar = h('div', { class: 'gp-subbar' });
  const narrowWrap = h('div', { class: 'gp-narrow-group' });
  const narrowSel = h('select', { 'aria-label': '그룹' });
  narrowWrap.append(narrowSel);
  const rail = h('nav', { class: 'gp-rail', 'aria-label': '모델사 그룹' });
  const listEl = h('ul', { class: 'gp-list', id: listId, role: 'listbox' });
  const listWrap = h('div', { class: 'gp-list-wrap' }, listEl);
  const body = h('div', { class: 'gp-body' }, rail, listWrap);
  const foot = h('div', { class: 'gp-foot' });

  pop.append(head, subbar, narrowWrap, body, foot);
  document.body.append(pop);

  const position = () => {
    const r = anchorEl.getBoundingClientRect();
    const pw = pop.offsetWidth || 640;
    const ph = pop.offsetHeight || 430;
    const vw = window.innerWidth, vh = window.innerHeight;
    let left = r.left;
    if (left + pw > vw - 12) left = Math.max(12, vw - pw - 12);
    let top = r.bottom + 4;
    if (top + ph > vh - 12 && r.top - ph - 4 >= 12) top = r.top - ph - 4;
    else if (top + ph > vh - 12) top = Math.max(12, vh - ph - 12);
    pop.style.left = Math.round(left) + 'px';
    pop.style.top = Math.round(top) + 'px';
  };

  let curOptions = [];
  const pick = (opt) => {
    closeGroupedPicker();
    opts.onSelect && opts.onSelect(opt.value, opt.item || null, opt.kind);
  };

  const renderSubbar = () => {
    const hasSrc = sources.length > 0;
    const hasFree = items.some(it => it.isFree);
    if (!hasSrc && !hasFree && !opts.onRefresh) { subbar.classList.add('hidden'); return; }
    subbar.classList.remove('hidden');
    const srcCnt = new Map();
    for (const it of items) {
      if (onlyFree && !it.isFree) continue;
      srcCnt.set(it.sourceId, (srcCnt.get(it.sourceId) || 0) + 1);
    }
    const pills = hasSrc ? [
      h('button', { type: 'button', class: 'gp-src-pill' + (sourceFilter === '' ? ' on' : ''), onclick: () => { sourceFilter = ''; active = 0; render(); } }, `전체 제공사 (${[...srcCnt.values()].reduce((a, b) => a + b, 0)})`),
      ...sources.map(s0 => {
        const cnt = srcCnt.get(s0.id) || 0;
        return h('button', {
          type: 'button',
          class: 'gp-src-pill' + (sourceFilter === s0.id ? ' on' : ''),
          style: cnt === 0 && sourceFilter !== s0.id ? 'opacity:.55' : null,
          onclick: () => { sourceFilter = s0.id; active = 0; render(); },
        }, h('span', { class: 'dot', style: `background:${SRC_COLOR[s0.id] || 'var(--s-other)'};margin-right:2px` }), `${s0.name} (${cnt})`);
      }),
    ] : [];
    const right = h('span', { class: 'gp-subbar-right' });
    if (hasFree) {
      const fChk = h('input', { type: 'checkbox', checked: onlyFree, onchange: e => { onlyFree = e.target.checked; active = 0; render(); } });
      right.append(h('label', { class: 'row-flex', style: 'cursor:pointer' }, fChk, '무료만'));
    }
    if (opts.onRefresh) {
      const rBtn = h('button', { type: 'button', class: 'btn small', onclick: async () => {
        rBtn.disabled = true; rBtn.textContent = '갱신 중';
        try {
          const refreshed = await opts.onRefresh();
          if (refreshed) {
            items = refreshed.items || items;
            groups = refreshed.groups || groups;
            sources = refreshed.sources || sources;
            render();
          }
        } finally { rBtn.disabled = false; rBtn.textContent = '갱신'; }
      } }, '갱신');
      right.append(rBtn);
    }
    put(subbar, ...pills, right);
  };

  const orderGroups = (allItems) => {
    const cnt = new Map();
    for (const it of allItems) cnt.set(groupOf(it), (cnt.get(groupOf(it)) || 0) + 1);
    const known = new Map(groups.map(g => [g.key, g]));
    const keys = groups.length
      ? [...groups.map(g => g.key).filter(k => cnt.has(k)), ...[...cnt.keys()].filter(k => !known.has(k))]
      : [...cnt.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([k]) => k);
    const ord = keys.filter(k => k !== OTHER);
    if (cnt.has(OTHER)) ord.push(OTHER);
    return ord.map(k => known.get(k) || { key: k, label: k === OTHER ? '기타' : k });
  };

  const render = () => {
    clearBtn.classList.toggle('hidden', !search);
    renderSubbar();
    const scoped = items.filter(it => {
      if (sourceFilter && it.sourceId !== sourceFilter) return false;
      if (onlyFree && !it.isFree) return false;
      return true;
    });
    const term = search.trim().toLowerCase();
    const matched = term ? scoped.filter(it => [it.value, labelOf(it), it.sub || '', ...(it.keywords || [])].some(s0 => String(s0).toLowerCase().includes(term))) : scoped;
    const counts = new Map([[ALL, matched.length]]);
    for (const it of matched) counts.set(groupOf(it), (counts.get(groupOf(it)) || 0) + 1);

    const ordered = orderGroups(scoped);
    const multiGroup = ordered.length > 1;
    pop.classList.toggle('single', !multiGroup);
    rail.classList.toggle('hidden', !multiGroup);
    narrowWrap.classList.toggle('hidden', !multiGroup);
    if (!multiGroup) group = ALL;
    const railItems = [{ key: ALL, label: '전체' }, ...ordered];
    if (group !== ALL && !ordered.some(g => g.key === group)) group = ALL;

    if (multiGroup) {
      put(rail, ...railItems.map(g => {
        const n = counts.get(g.key) || 0;
        const on = group === g.key;
        const gIcon = g.key === ALL ? icon('models', 'ic lg') : (typeof g.icon === 'function' ? g.icon() : null);
        return h('button', {
          type: 'button', class: 'gp-grp' + (on ? ' on' : '') + (!on && n === 0 ? ' zero' : ''),
          'aria-current': on ? 'true' : null,
          onclick: () => { group = g.key; active = 0; render(); searchIn.focus(); },
        }, gIcon, h('span', { class: 'gp-grp-lbl' }, g.label), h('span', { class: 'gp-grp-cnt' }, fN(n)));
      }));
      put(narrowSel, ...railItems.map(g => h('option', { value: g.key, selected: group === g.key }, `${g.label} (${counts.get(g.key) || 0})`)));
    }

    const filtered = group === ALL ? matched : matched.filter(it => groupOf(it) === group);
    const shown = filtered.slice(0, maxRendered);
    const byVal = new Map(items.map(it => [it.value, it]));
    const rawTerm = search.trim();
    curOptions = [
      ...shown.map(item => ({ kind: 'item', value: item.value, item })),
      ...(opts.allowCustom && rawTerm && !byVal.has(rawTerm) ? [{ kind: 'custom', value: rawTerm }] : []),
    ];
    if (active >= curOptions.length) active = Math.max(0, curOptions.length - 1);

    if (!curOptions.length) {
      put(listEl, h('li', { class: 'gp-empty' }, opts.emptyText || '조건에 맞는 항목 없음'));
    } else {
      put(listEl, ...curOptions.map((o, i) => {
        const isSel = o.kind !== 'custom' && o.value === currentVal;
        const isAct = i === active;
        const rowIcon = o.kind === 'item'
          ? (typeof o.item.icon === 'function' ? o.item.icon() : null)
          : h('span', { class: 'muted' }, '✎');
        const main = o.kind === 'item'
          ? h('span', { class: 'gp-opt-main' },
              h('span', { class: 'gp-opt-title' }, labelOf(o.item)),
              o.item.sub && o.item.sub !== labelOf(o.item) ? h('span', { class: 'gp-opt-sub' }, o.item.sub) : null)
          : h('span', { class: 'gp-opt-main' }, h('span', { class: 'gp-opt-title' }, o.value));
        const hint = o.kind === 'item' ? (o.item.hint || '') : '직접 입력';
        return h('li', {
          id: `${listId}-${i}`, role: 'option', 'aria-selected': isSel ? 'true' : 'false',
          class: 'gp-opt' + (isSel ? ' selected' : '') + (isAct ? ' active' : ''),
          onmousemove: () => { if (active !== i) { active = i; updateActiveHighlight(); } },
          onmousedown: e => e.preventDefault(),
          onclick: () => pick(o),
        }, rowIcon, main, hint ? h('span', { class: 'gp-opt-hint' }, hint) : null, h('span', { class: 'gp-opt-chk' }, isSel ? '✓' : ''));
      }));
      if (filtered.length > shown.length) {
        listEl.append(h('li', { class: 'gp-more' }, `${fN(filtered.length - shown.length)}개 더 — 검색으로 좁히세요`));
      }
    }

    const cur = currentVal ? byVal.get(currentVal) : null;
    const curGrp = cur ? (railItems.find(g => g.key === groupOf(cur))?.label || cur.group || '') : '';
    put(foot,
      cur && typeof cur.icon === 'function' ? cur.icon() : null,
      h('span', { class: 'gp-foot-lbl' }, '선택됨:'),
      h('span', { class: 'gp-foot-val' }, cur ? labelOf(cur) : (currentVal || '없음')),
      curGrp ? h('span', { class: 'gp-foot-grp' }, `(${curGrp})`) : null,
      cur?.hint ? h('span', { class: 'gp-foot-hint' }, cur.hint) : null);
    position();
  };

  const updateActiveHighlight = () => {
    const rows = listEl.querySelectorAll('.gp-opt');
    rows.forEach((el, idx) => el.classList.toggle('active', idx === active));
    const actEl = rows[active];
    if (actEl) {
      searchIn.setAttribute('aria-activedescendant', actEl.id);
      actEl.scrollIntoView({ block: 'nearest' });
    }
  };

  narrowSel.addEventListener('change', () => { group = narrowSel.value; active = 0; render(); });
  searchIn.addEventListener('input', () => { search = searchIn.value; active = 0; render(); });
  searchIn.addEventListener('keydown', e => {
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (!curOptions.length) return;
      active = (active + (e.key === 'ArrowDown' ? 1 : -1) + curOptions.length) % curOptions.length;
      updateActiveHighlight();
    } else if (e.key === 'Enter') {
      e.preventDefault();
      if (curOptions[active]) pick(curOptions[active]);
    } else if (e.key === 'Escape') {
      e.preventDefault();
      closeGroupedPicker();
    }
  });

  const onDocDown = e => {
    if (pop.contains(e.target) || anchorEl.contains(e.target)) return;
    closeGroupedPicker();
  };
  const onKey = e => { if (e.key === 'Escape') closeGroupedPicker(); };
  const onResize = () => { if (!anchorEl.isConnected) closeGroupedPicker(); else position(); };
  setTimeout(() => {
    document.addEventListener('mousedown', onDocDown, true);
    window.addEventListener('keydown', onKey);
    window.addEventListener('resize', onResize);
  }, 0);
  _gpActive = {
    anchor: anchorEl, pop,
    cleanup: () => {
      document.removeEventListener('mousedown', onDocDown, true);
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('resize', onResize);
    },
  };

  render();
  if (currentVal) {
    const idx = curOptions.findIndex(o => o.kind === 'item' && o.value === currentVal);
    if (idx >= 0) { active = idx; updateActiveHighlight(); }
  }
  searchIn.focus();
}

// ------------------------------------------------------------ 모델 별칭(Alias) 통합 CRUD
let ALIAS_CATALOG_CACHE = null;
async function loadAliasCatalog(refresh = false) {
  if (!refresh && ALIAS_CATALOG_CACHE) return ALIAS_CATALOG_CACHE;
  const cat = await api('aliases/catalog' + (refresh ? '?refresh=1' : ''));
  ALIAS_CATALOG_CACHE = cat;
  return cat;
}
function buildModelPickerData(cat) {
  const items = (cat.models || []).map(m => {
    const priceTag = m.is_free ? '무료' : (m.prompt_per_million != null ? `${fPerM(m.prompt_per_million)}/${fPerM(m.completion_per_million)}` : '');
    const ctxTag = m.context_length ? fCtx(m.context_length) : '';
    const hint = [priceTag, ctxTag].filter(Boolean).join(' · ');
    return {
      value: m.catalog_id,
      label: m.display_name || cleanModel(m.upstream),
      sub: cleanModel(m.upstream),
      group: m.vendor || 'other',
      sourceId: m.source_id,
      isFree: !!m.is_free,
      hint,
      icon: () => modelLogo(m.upstream, m.model_slug),
      keywords: [m.upstream, m.full_id, m.model_slug, m.vendor, m.vendor_label, m.source_name],
      raw: m,
    };
  });
  const groups = (cat.vendors || []).map(v => ({
    key: v.vendor,
    label: v.label || v.vendor,
    icon: () => modelLogo(`${v.vendor}/model`, v.vendor),
  }));
  return { items, groups, sources: cat.sources || [] };
}
function buildFallbackPickerData(allAliasRows, { selfAlias = '', exclude = [], allowValue = '', allSources = [] } = {}) {
  const ex = new Set((exclude || []).filter(a => a && a !== allowValue));
  const candidates = (allAliasRows || []).filter(r => r.alias && r.alias !== selfAlias && !ex.has(r.alias));
  const vendorMap = new Map();
  const srcMap = new Map();
  const srcSort = new Map();
  for (const s0 of (allSources || [])) {
    if (!s0 || !s0.id || s0.kind === 'virtual') continue;
    srcMap.set(s0.id, { id: s0.id, name: s0.name || s0.id });
    srcSort.set(s0.id, s0.sort ?? 100);
  }
  const items = candidates.map(r => {
    const v = r.vendor || 'other';
    const vl = r.vendor_label || v;
    const prev = vendorMap.get(v);
    vendorMap.set(v, { key: v, label: vl, count: (prev ? prev.count : 0) + 1 });
    const sid = r.source_id || 'other';
    const sname = r.source_name || (sid === 'other' ? '미분류' : sid);
    if (!srcMap.has(sid)) srcMap.set(sid, { id: sid, name: sname });
    const lim = r.limits || {};
    const isFree = lim.input_cost_per_token === 0 && lim.output_cost_per_token === 0;
    const priceTag = isFree ? '무료' : (lim.input_cost_per_token != null ? `${fPerM(lim.input_cost_per_token * 1e6)}/${fPerM((lim.output_cost_per_token ?? 0) * 1e6)}` : '');
    const ctxTag = lim.max_input_tokens ? fCtx(lim.max_input_tokens) : '';
    const hint = [priceTag, ctxTag, sname].filter(Boolean).join(' · ');
    return {
      value: r.alias,
      label: r.alias,
      sub: r.clean_model || cleanModel(r.upstream),
      group: v,
      sourceId: sid,
      isFree,
      hint,
      icon: () => modelLogo(r.upstream, r.alias),
      keywords: [r.alias, r.upstream, r.clean_model, v, vl, sname, r.description],
      raw: r,
    };
  });
  const groups = [...vendorMap.values()]
    .sort((a, b) => b.count - a.count || a.key.localeCompare(b.key))
    .map(g => ({ key: g.key, label: g.label, icon: () => modelLogo(`${g.key}/model`, g.key) }));
  const sources = [...srcMap.values()]
    .sort((a, b) => (srcSort.get(a.id) ?? 999) - (srcSort.get(b.id) ?? 999) || a.id.localeCompare(b.id));
  return { items, groups, sources };
}
function renderFallbackTagChain({ list, aliasByName, allAliasRows, allSources = [], selfAlias, disabled, reorder = false, onChange }) {
  const wrap = h('div', { class: 'alias-fb-chain' });
  const cur = [...(list || [])];
  cur.forEach((target, idx) => {
    if (idx > 0) wrap.append(h('span', { class: 'gp-arrow' }, '→'));
    const ref = aliasByName.get(target);
    const tagBtn = h('button', {
      type: 'button', class: 'gp-fb-tag-btn', disabled, title: ref ? `${target} (${ref.clean_model || cleanModel(ref.upstream)}) · 클릭해 교체` : `${target} · 클릭해 교체`,
      onclick: (e) => {
        e.stopPropagation();
        if (disabled) return;
        const data = buildFallbackPickerData(allAliasRows, { selfAlias, exclude: cur, allowValue: target, allSources });
        openGroupedPicker(tagBtn, {
          ...data, value: target, ariaLabel: '폴백 별칭 교체', searchPlaceholder: '폴백 별칭·원 모델 검색',
          onSelect: (val) => {
            if (!val || val === target) return;
            const next = [...cur];
            next[idx] = val;
            onChange(next);
          },
        });
      },
    }, modelLogo(ref?.upstream, target), h('span', {}, target));
    const pill = h('span', { class: 'gp-fb-tag' },
      tagBtn,
      reorder && idx > 0 ? h('button', { type: 'button', class: 'gp-fb-act gp-fb-mv', disabled, title: '앞으로', onclick: e => { e.stopPropagation(); const n = [...cur]; [n[idx - 1], n[idx]] = [n[idx], n[idx - 1]]; onChange(n); } }, '←') : null,
      reorder && idx < cur.length - 1 ? h('button', { type: 'button', class: 'gp-fb-act gp-fb-mv', disabled, title: '뒤로', onclick: e => { e.stopPropagation(); const n = [...cur]; [n[idx], n[idx + 1]] = [n[idx + 1], n[idx]]; onChange(n); } }, '→') : null,
      h('button', {
        type: 'button', class: 'gp-fb-act', disabled, title: '폴백 제거',
        onclick: e => { e.stopPropagation(); onChange(cur.filter((_, j) => j !== idx)); },
      }, '×'));
    wrap.append(pill);
  });
  const addBtn = h('button', {
    type: 'button', class: 'gp-tag-add', disabled, title: '폴백 추가',
    onclick: (e) => {
      e.stopPropagation();
      if (disabled) return;
      const data = buildFallbackPickerData(allAliasRows, { selfAlias, exclude: cur, allSources });
      openGroupedPicker(addBtn, {
        ...data, value: '', ariaLabel: '폴백 별칭 추가', searchPlaceholder: '추가할 폴백 별칭·원 모델 검색',
        emptyText: '해당 제공사에 등록된 폴백 별칭 없음',
        onSelect: (val) => {
          if (!val || cur.includes(val)) return;
          onChange([...cur, val]);
        },
      });
    },
  }, cur.length ? '+' : '+ 폴백');
  wrap.append(cur.length ? h('span', { class: 'gp-arrow' }, '→') : null, addBtn);
  return wrap;
}
function summarizeReasoningParams(r) {
  const tags = [];
  const rs = r.reasoning || {}, ps = r.params || {};
  if (rs.effort) tags.push(h('span', { class: 'tag blue' }, `추론 ${rs.effort}`));
  if (rs.thinking_type === 'enabled') tags.push(h('span', { class: 'tag blue' }, `thinking${rs.thinking_budget ? ' ' + fN(rs.thinking_budget) : ''}`));
  else if (rs.thinking_type === 'disabled') tags.push(h('span', { class: 'tag gray' }, 'thinking 끔'));
  if (rs.enable_thinking === true) tags.push(h('span', { class: 'tag blue' }, 'enable_thinking on'));
  else if (rs.enable_thinking === false) tags.push(h('span', { class: 'tag gray' }, 'enable_thinking off'));
  if (rs.merge_reasoning) tags.push(h('span', { class: 'tag' }, '추론병합'));
  if (ps.temperature != null) tags.push(h('span', { class: 'tag' }, `temp ${ps.temperature}`));
  if (ps.top_p != null) tags.push(h('span', { class: 'tag' }, `top_p ${ps.top_p}`));
  if (ps.max_tokens != null) tags.push(h('span', { class: 'tag' }, `max ${fN(ps.max_tokens)}`));
  if (ps.max_completion_tokens != null) tags.push(h('span', { class: 'tag' }, `out ${fN(ps.max_completion_tokens)}`));
  if (ps.timeout != null) tags.push(h('span', { class: 'tag' }, `${ps.timeout}s`));
  if (ps.rpm != null) tags.push(h('span', { class: 'tag' }, `RPM ${fN(ps.rpm)}`));
  if (ps.tpm != null) tags.push(h('span', { class: 'tag' }, `TPM ${fN(ps.tpm)}`));
  if (ps.extra_body && Object.keys(ps.extra_body).length) tags.push(h('span', { class: 'tag' }, 'extra_body'));
  return tags.length ? h('div', { class: 'alias-tags' }, tags) : h('span', { class: 'muted' }, '기본');
}
function openAliasModal({ mode = 'create', item = null, allAliasRows = [], allSources = [], defaultSourceId = '', onDone = null } = {}) {
  const isCreate = mode === 'create' || mode === 'clone';
  const init = item || {};
  const initRs = init.reasoning || {};
  const initPs = init.params || {};
  const initFb = init.fallbacks || { general: [], context_window: [], content_policy: [] };
  const aliasByName = new Map((allAliasRows || []).map(r => [r.alias, r]));

  const aliasInput = h('input', { type: 'text', value: mode === 'edit' ? (init.alias || '') : (mode === 'clone' && init.alias ? init.alias + '-copy' : ''), placeholder: '예: cybersc, coding-fast, claude-think-high' });
  const modeSel = h('select', {}, [['chat', '대화 (chat)'], ['embedding', '임베딩 (embedding)'], ['rerank', '재정렬 (rerank)'], ['completion', '완성 (completion)']].map(([v, l]) =>
    h('option', { value: v, selected: (init.mode || 'chat') === v }, l)));
  const descInput = h('input', { type: 'text', value: init.description || '', placeholder: '별칭 용도 메모(선택)' });

  // doksam-ui GroupedPicker 기반 원 모델 선택 트리거 + 선택 요약
  let cat = null;
  let pickedCatalogId = (init.source_id && init.upstream) ? `${init.source_id}::${init.upstream}` : '';
  let pickedSourceId = defaultSourceId || init.source_id || '';
  let pickedUpstream = init.upstream || '';
  let pickedApiBase = init.api_base || '';
  let pickedModelObj = null;

  const pickerTrigger = h('button', { type: 'button', class: 'gp-trigger' }, h('span', { class: 'muted' }, '통합 카탈로그 불러오는 중…'));
  const customApiBaseInput = h('input', { type: 'text', value: init.api_base || '', placeholder: '비우면 제공사 기본값 사용' });
  const customSourceSel = h('select', {});
  const customDetailBox = h('div', { class: 'alias-grid2 hidden' },
    field('직접 입력 제공사', customSourceSel),
    field('api_base (선택)', customApiBaseInput));
  const previewBox = h('div', { class: 'orca-preview' });
  const statusNote = h('div', { class: 'note' }, '통합 카탈로그 불러오는 중');

  // 추론 상세 설정
  const effortSel = h('select', {}, [
    ['', '기본값 (미지정)'], ['none', 'none (추론 안 함)'], ['minimal', 'minimal'], ['low', 'low'],
    ['medium', 'medium'], ['high', 'high'], ['xhigh', 'xhigh'], ['max', 'max'],
  ].map(([v, l]) => h('option', { value: v, selected: (initRs.effort || '') === v }, l)));
  const thinkTypeSel = h('select', {}, [
    ['', '미지정'], ['enabled', '사용 (enabled)'], ['disabled', '비활성 (disabled)'],
  ].map(([v, l]) => h('option', { value: v, selected: (initRs.thinking_type || '') === v }, l)));
  const thinkBudgetInput = h('input', { type: 'number', min: 1024, step: 1024, value: initRs.thinking_budget ?? '', placeholder: '예: 8192', disabled: (initRs.thinking_type || '') !== 'enabled' });
  thinkTypeSel.addEventListener('change', () => { thinkBudgetInput.disabled = thinkTypeSel.value !== 'enabled'; });
  const enableThinkVal = initRs.enable_thinking === true ? 'true' : initRs.enable_thinking === false ? 'false' : '';
  const enableThinkSel = h('select', {}, [
    ['', '미지정'], ['true', '켜기 (true · Qwen/vLLM)'], ['false', '끄기 (false · Qwen/vLLM)'],
  ].map(([v, l]) => h('option', { value: v, selected: enableThinkVal === v }, l)));
  const mergeReasonChk = h('input', { type: 'checkbox', checked: !!initRs.merge_reasoning });

  // 폴백 체인: 목록과 100% 동일한 [태그 ×] → [+] + GroupedPicker 패턴
  const fbState = {
    general: [...(initFb.general || [])],
    context_window: [...(initFb.context_window || [])],
    content_policy: [...(initFb.content_policy || [])],
  };
  const fbBoxes = { general: h('div'), context_window: h('div'), content_policy: h('div') };
  const drawFbBoxes = () => {
    const selfAlias = aliasInput.value.trim();
    for (const key of ['general', 'context_window', 'content_policy']) {
      put(fbBoxes[key], renderFallbackTagChain({
        list: fbState[key], aliasByName, allAliasRows, allSources, selfAlias, disabled: false, reorder: true,
        onChange: next => { fbState[key] = next; drawFbBoxes(); },
      }));
    }
  };
  drawFbBoxes();
  aliasInput.addEventListener('input', drawFbBoxes);

  // 생성 · 런타임 상세 파라미터
  const numIn = (val, ph, step = 'any', min = '0', max = null) => h('input', { type: 'number', value: val ?? '', placeholder: ph, step, min, max });
  const tempIn = numIn(initPs.temperature, '예: 0.7', '0.05', '0', '2');
  const topPIn = numIn(initPs.top_p, '예: 0.95', '0.05', '0', '1');
  const maxTokIn = numIn(initPs.max_tokens, '예: 8192', '1', '1');
  const maxCompIn = numIn(initPs.max_completion_tokens, '예: 16384', '1', '1');
  const seedIn = numIn(initPs.seed, '선택', '1', '0');
  const timeoutIn = numIn(initPs.timeout, '예: 120', '1', '1');
  const retriesIn = numIn(initPs.max_retries, '예: 2', '1', '0');
  const rpmIn = numIn(initPs.rpm, '분당 요청', '1', '1');
  const tpmIn = numIn(initPs.tpm, '분당 토큰', '1', '1');
  const dropVal = initPs.drop_params === true ? 'true' : initPs.drop_params === false ? 'false' : '';
  const dropSel = h('select', {}, [['', '미지정'], ['true', '사용 (true)'], ['false', '미사용 (false)']].map(([v, l]) =>
    h('option', { value: v, selected: dropVal === v }, l)));
  const extraBodyIn = h('textarea', { rows: 3, class: 'mono', placeholder: '{"top_k": 40}' },
    initPs.extra_body ? JSON.stringify(initPs.extra_body, null, 2) : '');
  const hasAdvanced = [initPs.temperature, initPs.top_p, initPs.max_tokens, initPs.max_completion_tokens, initPs.seed,
    initPs.timeout, initPs.max_retries, initPs.rpm, initPs.tpm, initPs.drop_params, initPs.extra_body].some(v => v != null && v !== '');
  const checkAfterChk = h('input', { type: 'checkbox' });
  const submitBtn = h('button', { class: 'btn primary', disabled: !pickedUpstream }, isCreate ? '별칭 생성' : '설정 저장');

  const syncModelView = () => {
    const m = pickedModelObj;
    const isCustom = !m && !!pickedUpstream;
    customDetailBox.classList.toggle('hidden', !isCustom);
    submitBtn.disabled = !pickedUpstream;
    if (m) {
      const priceTag = m.is_free ? '무료' : (m.prompt_per_million != null ? `${fPerM(m.prompt_per_million)}/${fPerM(m.completion_per_million)}` : '');
      put(pickerTrigger,
        h('span', { class: 'gp-trigger-main' },
          modelLogo(m.upstream, m.model_slug),
          h('span', { class: 'gp-trigger-label' }, m.display_name || cleanModel(m.upstream)),
          h('span', { class: 'lf-raw' }, cleanModel(m.upstream))),
        h('span', { class: 'gp-trigger-hint' }, `${m.source_name}${priceTag ? ' · ' + priceTag : ''}`),
        h('span', { class: 'gp-caret' }, '⇅'));
      const priceText = m.is_free ? '무료 ($0 / $0)' : (m.prompt_per_million != null || m.completion_per_million != null
        ? `입력 ${fPerM(m.prompt_per_million)} · 출력 ${fPerM(m.completion_per_million)} / 1M` : '단가 정보 없음');
      put(previewBox, h('div', { class: 'orca-preview-grid' },
        h('span', { class: 'muted' }, '원 모델'), h('span', { class: 'lf-m' }, modelLogo(m.upstream, m.model_slug), h('b', {}, m.display_name || cleanModel(m.upstream)), h('span', { class: 'lf-raw' }, m.upstream)),
        h('span', { class: 'muted' }, '제공사 · 모델사'), h('span', {}, `${m.source_name} · ${m.vendor_label}`),
        h('span', { class: 'muted' }, '컨텍스트 / 최대 출력'), h('span', {}, `${fN(m.context_length)} / ${fN(m.max_completion_tokens)}`),
        h('span', { class: 'muted' }, '1M 토큰 단가'), h('span', {}, priceText)));
    } else if (pickedUpstream) {
      put(pickerTrigger,
        h('span', { class: 'gp-trigger-main' }, modelLogo(pickedUpstream, ''), h('span', { class: 'gp-trigger-label mono' }, pickedUpstream)),
        h('span', { class: 'gp-trigger-hint' }, '직접 입력'),
        h('span', { class: 'gp-caret' }, '⇅'));
      put(previewBox, h('div', { class: 'orca-preview-grid' },
        h('span', { class: 'muted' }, '직접 입력 원 모델'), h('span', { class: 'lf-m mono' }, modelLogo(pickedUpstream, ''), pickedUpstream),
        h('span', { class: 'muted' }, '제공사 / api_base'), h('span', {}, `${customSourceSel.value || pickedSourceId || '-'} · ${customApiBaseInput.value.trim() || '(제공사 기본)'}`)));
    } else {
      put(pickerTrigger,
        h('span', { class: 'gp-trigger-main' }, h('span', { class: 'muted' }, '원 모델 선택 (제공사·모델사·검색)…')),
        h('span', { class: 'gp-caret' }, '⇅'));
      put(previewBox, h('div', { class: 'note' }, '위 선택기를 눌러 제공사·모델사·원 모델을 고르세요.'));
    }
  };

  pickerTrigger.onclick = () => {
    if (!cat) return;
    const data = buildModelPickerData(cat);
    openGroupedPicker(pickerTrigger, {
      ...data,
      value: pickedCatalogId || pickedUpstream,
      initialSource: pickedModelObj ? '' : (defaultSourceId || ''),
      allowCustom: true,
      ariaLabel: '원 모델 선택',
      searchPlaceholder: '모델·모델사(딥시크·알리바바 등)·제공사 검색 또는 직접 입력',
      onRefresh: async () => {
        cat = await loadAliasCatalog(true);
        statusNote.textContent = `제공사 ${fN(cat.sources.length)}곳 · 모델사 ${fN(cat.vendors.length)}곳 · 전체 ${fN(cat.models.length)}개 · 갱신 ${cat.fetched_at ? fT(cat.fetched_at) : '-'}`;
        return buildModelPickerData(cat);
      },
      onSelect: (val, pickedItem, kind) => {
        if (kind === 'custom') {
          pickedModelObj = null;
          pickedCatalogId = '';
          pickedUpstream = val;
          pickedSourceId = customSourceSel.value || pickedSourceId || 'orca-router';
        } else if (pickedItem?.raw) {
          const m = pickedItem.raw;
          pickedModelObj = m;
          pickedCatalogId = m.catalog_id;
          pickedSourceId = m.source_id;
          pickedUpstream = m.upstream;
          pickedApiBase = m.api_base || '';
          if (mode === 'create' && m.mode) modeSel.value = m.mode;
        }
        syncModelView();
      },
    });
  };

  const bindCatalog = (data) => {
    cat = data;
    put(customSourceSel, ...(cat.sources || []).map(s0 => h('option', { value: s0.id, selected: s0.id === (pickedSourceId || 'orca-router') }, s0.name)));
    const hit = (cat.models || []).find(m => m.catalog_id === pickedCatalogId || (pickedUpstream && m.upstream === pickedUpstream && (!pickedSourceId || m.source_id === pickedSourceId)));
    if (hit) {
      pickedModelObj = hit;
      pickedCatalogId = hit.catalog_id;
      pickedSourceId = hit.source_id;
      pickedUpstream = hit.upstream;
      pickedApiBase = hit.api_base || '';
    }
    const fetched = cat.fetched_at ? fT(cat.fetched_at) : '-';
    const baseText = `제공사 ${fN(cat.sources.length)}곳 · 모델사 ${fN(cat.vendors.length)}곳 · 전체 모델 ${fN(cat.models.length)}개 · 갱신 ${fetched}`;
    statusNote.textContent = cat.warning ? `${baseText} · 주의: ${cat.warning}` : baseText;
    syncModelView();
  };
  customSourceSel.addEventListener('change', () => { pickedSourceId = customSourceSel.value; syncModelView(); });
  customApiBaseInput.addEventListener('input', syncModelView);

  const parseNum = (inp, isInt = false) => {
    const v = inp.value.trim();
    if (v === '') return null;
    const n = isInt ? parseInt(v, 10) : parseFloat(v);
    return Number.isFinite(n) ? n : NaN;
  };

  submitBtn.onclick = async () => {
    const alias = aliasInput.value.trim();
    if (!alias) { toast('별칭 이름 필수', true); return; }
    let extraBody = null;
    const ebTxt = extraBodyIn.value.trim();
    if (ebTxt) {
      try {
        extraBody = JSON.parse(ebTxt);
        if (!extraBody || typeof extraBody !== 'object' || Array.isArray(extraBody)) throw new Error('JSON 객체 형식 필요');
      } catch (e) { toast('extra_body JSON 오류: ' + e.message, true); return; }
    }
    if (!pickedUpstream) { toast('원 모델 선택 필수', true); return; }

    const body = {
      alias,
      source_id: (pickedModelObj ? pickedModelObj.source_id : customSourceSel.value) || pickedSourceId || undefined,
      catalog_id: pickedModelObj ? pickedModelObj.catalog_id : undefined,
      upstream: pickedUpstream,
      api_base: pickedModelObj ? (pickedModelObj.api_base || undefined) : (customApiBaseInput.value.trim() || undefined),
      mode: modeSel.value,
      description: descInput.value.trim(),
      reasoning: {
        effort: effortSel.value,
        thinking_type: thinkTypeSel.value,
        thinking_budget: thinkTypeSel.value === 'enabled' ? parseNum(thinkBudgetInput, true) : null,
        enable_thinking: enableThinkSel.value === 'true' ? true : enableThinkSel.value === 'false' ? false : null,
        merge_reasoning: mergeReasonChk.checked,
      },
      params: {
        temperature: parseNum(tempIn),
        top_p: parseNum(topPIn),
        max_tokens: parseNum(maxTokIn, true),
        max_completion_tokens: parseNum(maxCompIn, true),
        seed: parseNum(seedIn, true),
        timeout: parseNum(timeoutIn),
        max_retries: parseNum(retriesIn, true),
        rpm: parseNum(rpmIn, true),
        tpm: parseNum(tpmIn, true),
        drop_params: dropSel.value === 'true' ? true : dropSel.value === 'false' ? false : null,
        extra_body: extraBody,
      },
      fallbacks: {
        general: fbState.general,
        context_window: fbState.context_window,
        content_policy: fbState.content_policy,
      },
      check_after: checkAfterChk.checked,
    };

    submitBtn.disabled = true;
    const prevLabel = submitBtn.textContent;
    submitBtn.textContent = '저장 중';
    try {
      const res = isCreate
        ? await api('aliases', { method: 'POST', body })
        : await api('aliases/' + encodeURIComponent(init.model_id), { method: 'PATCH', body });
      closeModal();
      const chkMsg = res.check ? (res.check.ok ? ` · 점검 정상 ${fN(res.check.latency_ms)}ms` : ' · 점검 실패') : '';
      toast(`${isCreate ? '별칭 생성' : '별칭 저장'} 완료: ${res.alias} → ${cleanModel(res.upstream)}${chkMsg}`, !!(res.check && !res.check.ok));
      if (onDone) onDone(res); else route();
    } catch (e) {
      toast(e.message, true);
      submitBtn.disabled = false;
      submitBtn.textContent = prevLabel;
    }
  };

  const form = h('div', { class: 'alias-form' },
    h('div', { class: 'alias-sec' },
      h('div', { class: 'alias-sec-title' }, '1. 별칭 기본 정보'),
      h('div', { class: 'alias-grid3' },
        field('별칭 (게이트웨이 호출 모델명)', aliasInput, '영문·숫자 시작, ._- 허용 (최대 64자)'),
        field('모드', modeSel, '게이트웨이 라우팅 유형'),
        field('메모 (선택)', descInput, '용도 설명'))),
    h('div', { class: 'alias-sec' },
      h('div', { class: 'alias-sec-title' }, '2. 원 모델 선택 (제공사 · 모델사 · 검색)', statusNote),
      pickerTrigger,
      customDetailBox,
      previewBox),
    h('div', { class: 'alias-sec' },
      h('div', { class: 'alias-sec-title' }, '3. 추론 (Reasoning · Thinking) 상세 설정'),
      h('div', { class: 'alias-grid4' },
        field('추론 강도 (reasoning_effort)', effortSel),
        field('확장 사고 (thinking)', thinkTypeSel),
        field('사고 토큰 한도 (budget_tokens)', thinkBudgetInput),
        field('템플릿 사고 (enable_thinking)', enableThinkSel)),
      h('label', { class: 'row-flex' }, mergeReasonChk, '추론 내용을 응답 본문에 병합 (merge_reasoning_content_in_choices)')),
    h('div', { class: 'alias-sec' },
      h('div', { class: 'alias-sec-title' }, '4. 폴백 (Fallback) 체인', h('span', { class: 'note' }, '태그 클릭 = 교체 · + 클릭 = 계속 추가 · × = 제거')),
      field('일반 오류 폴백 (general)', fbBoxes.general),
      h('details', { class: 'alias-details', open: fbState.context_window.length > 0 || fbState.content_policy.length > 0 },
        h('summary', {}, '조건별 폴백 (컨텍스트 초과 · 콘텐츠 정책)'),
        h('div', { class: 'alias-grid2' },
          field('컨텍스트 초과 폴백 (context_window)', fbBoxes.context_window),
          field('콘텐츠 정책 폴백 (content_policy)', fbBoxes.content_policy)))),
    h('details', { class: 'alias-details', open: hasAdvanced },
      h('summary', {}, '5. 생성 · 런타임 상세 파라미터 (temperature · 토큰 · 제한 · extra_body)'),
      h('div', { class: 'alias-grid4' },
        field('temperature (0~2)', tempIn),
        field('top_p (0~1)', topPIn),
        field('max_tokens', maxTokIn),
        field('max_completion_tokens', maxCompIn),
        field('timeout (초)', timeoutIn),
        field('max_retries', retriesIn),
        field('RPM 한도', rpmIn),
        field('TPM 한도', tpmIn),
        field('seed', seedIn),
        field('drop_params', dropSel)),
      field('추가 extra_body (JSON)', extraBodyIn, 'enable_thinking 외 공급자 전용 옵션(JSON 객체)')),
    h('label', { class: 'row-flex' }, checkAfterChk, '저장 후 연결 점검 실행'));

  const title = mode === 'edit' ? `모델 별칭 설정: ${init.alias}` : (mode === 'clone' ? `모델 별칭 복제: ${init.alias}` : '모델 별칭 추가');
  openModal(title, form, [
    h('button', { class: 'btn', onclick: closeModal }, '취소'),
    submitBtn,
  ]);
  loadAliasCatalog(false).then(bindCatalog).catch(e => { statusNote.textContent = '카탈로그 조회 실패: ' + e.message; toast(e.message, true); });
}

ROUTES.aliases = async (view, _, params) => {
  const st = { hours: params.hours || '168', q: params.q || '', source: params.source || '', vendor: params.vendor || '' };
  let [d, catInit] = await Promise.all([api('aliases' + qs({ hours: st.hours })), loadAliasCatalog(false).catch(() => null)]);
  let cat = catInit;
  let aliasByName = new Map(d.rows.map(r => [r.alias, r]));
  const rebuildAliasIndex = () => { aliasByName = new Map(d.rows.map(r => [r.alias, r])); };

  const kpiWrap = h('div', { class: 'kpis' });
  const renderKpis = () => {
    const fbCount = d.rows.filter(r => (r.fallbacks?.general?.length || 0) + (r.fallbacks?.context_window?.length || 0) + (r.fallbacks?.content_policy?.length || 0) > 0).length;
    const rsCount = d.rows.filter(r => r.reasoning && (r.reasoning.effort || r.reasoning.thinking_type || r.reasoning.enable_thinking != null)).length;
    const totReq = d.rows.reduce((a, r) => a + (r.stats?.n || 0), 0);
    put(kpiWrap,
      kpi('등록 별칭', fN(d.rows.length), '게이트웨이 /v1/models 노출'),
      kpi('추론 설정', fN(rsCount), 'effort · thinking · enable_thinking'),
      kpi('폴백 설정', fN(fbCount), h('a', { href: '#/fallbacks' }, '폴백 구조')),
      kpi('기간 요청', fN(totReq), `최근 ${RANGES.find(x => x[0] === st.hours)?.[1] || st.hours + '시간'}`));
  };

  const qIn = h('input', { type: 'search', value: st.q, placeholder: '별칭·원 모델·모델사 검색' });
  const srcSel = h('select', { onchange: () => drawTable() });
  const vendSel = h('select', { onchange: () => drawTable() });
  const syncFilterOpts = () => {
    const curSrc = srcSel.value || st.source || '';
    const curVend = vendSel.value || st.vendor || '';
    const srcOpts = [...new Map(d.rows.map(r => [r.source_id || '', r.source_name || '미분류'])).entries()];
    const vendOpts = [...new Map(d.rows.map(r => [r.vendor || 'other', r.vendor_label || r.vendor || '기타'])).entries()];
    put(srcSel, h('option', { value: '' }, '전체 제공사'),
      ...srcOpts.map(([id, name]) => h('option', { value: id, selected: curSrc === id }, name)));
    put(vendSel, h('option', { value: '' }, '전체 모델사'),
      ...vendOpts.map(([v, l]) => h('option', { value: v, selected: curVend === v }, l)));
  };
  const tblBox = h('div');

  const refreshInPlace = async () => {
    const sx = window.scrollX, sy = window.scrollY;
    try {
      const fresh = await api('aliases' + qs({ hours: st.hours }));
      d = fresh;
      rebuildAliasIndex();
      syncFilterOpts();
      renderKpis();
      drawTable();
      window.scrollTo(sx, sy);
    } catch (e) { toast(e.message, true); }
  };

  const check = async (models) => {
    toast(`연결 점검 중: ${models.length}개 별칭`);
    try {
      const r = await api('sources/check', { method: 'POST', body: { models } });
      const nowIso = new Date().toISOString();
      for (const x of (r.results || [])) {
        const rec = aliasByName.get(x.model);
        if (rec) rec.health = { ok: !!x.ok, latency_ms: x.latency_ms, at: nowIso };
      }
      toast(`점검 완료: 정상 ${r.results.filter(x => x.ok).length} / ${r.results.length}`);
      drawTable();
    } catch (e) { toast(e.message, true); }
  };
  const delAlias = (r) => {
    const refs = d.rows.filter(x => [...(x.fallbacks?.general || []), ...(x.fallbacks?.context_window || []), ...(x.fallbacks?.content_policy || [])].includes(r.alias)).map(x => x.alias);
    const warn = refs.length ? ` 주의: ${refs.join(', ')} 폴백 대상으로 참조 중.` : '';
    confirmBox('모델 별칭 삭제', `별칭 "${r.alias}" (${cleanModel(r.upstream)}) 삭제. 게이트웨이 /v1/models 및 해당 별칭의 폴백 규칙 제거.${warn}`, '삭제', async () => {
      try {
        await api('aliases/' + encodeURIComponent(r.model_id), { method: 'DELETE' });
        d.rows = d.rows.filter(x => x.model_id !== r.model_id);
        for (const x of d.rows) {
          if (!x.fallbacks) continue;
          for (const k of ['general', 'context_window', 'content_policy']) {
            if (Array.isArray(x.fallbacks[k])) x.fallbacks[k] = x.fallbacks[k].filter(a => a !== r.alias);
          }
        }
        rebuildAliasIndex();
        syncFilterOpts();
        renderKpis();
        drawTable();
        toast(`별칭 삭제 완료: ${r.alias}`);
      } catch (e) { toast(e.message, true); }
    }, true);
  };
  const inlineSwapModel = async (r, anchor) => {
    if (!ME.admin || !r.model_id || r.source_kind === 'virtual') return;
    if (!cat) {
      try { cat = await loadAliasCatalog(false); } catch (e) { toast(e.message, true); return; }
    }
    const data = buildModelPickerData(cat);
    const curVal = r.source_id && r.upstream ? `${r.source_id}::${r.upstream}` : r.upstream;
    openGroupedPicker(anchor, {
      ...data,
      value: curVal,
      allowCustom: true,
      ariaLabel: `${r.alias} 원 모델 선택`,
      searchPlaceholder: `${r.alias} 원 모델 검색 (제공사·모델사·모델명)`,
      onRefresh: async () => { cat = await loadAliasCatalog(true); return buildModelPickerData(cat); },
      onSelect: async (val, pickedItem, kind) => {
        const body = kind === 'custom'
          ? { source_id: r.source_id || 'orca-router', upstream: val }
          : { catalog_id: pickedItem.raw.catalog_id, source_id: pickedItem.raw.source_id, upstream: pickedItem.raw.upstream, api_base: pickedItem.raw.api_base || undefined };
        if (body.upstream === r.upstream && body.source_id === r.source_id) return;
        anchor.disabled = true;
        try {
          const res = await api('aliases/' + encodeURIComponent(r.model_id), { method: 'PATCH', body });
          const raw = pickedItem?.raw;
          r.upstream = res.upstream || body.upstream;
          r.clean_model = cleanModel(r.upstream);
          if (raw) {
            r.source_id = raw.source_id || r.source_id;
            r.source_name = raw.source_name || r.source_name;
            r.source_kind = raw.source_kind || r.source_kind;
            r.vendor = raw.vendor || r.vendor;
            r.vendor_label = raw.vendor_label || r.vendor_label;
            r.api_base = raw.api_base ?? r.api_base;
            r.limits = {
              ...(r.limits || {}),
              max_input_tokens: raw.context_length ?? r.limits?.max_input_tokens,
              max_output_tokens: raw.max_completion_tokens ?? r.limits?.max_output_tokens,
              input_cost_per_token: raw.prompt_cost ?? (raw.is_free ? 0 : r.limits?.input_cost_per_token),
              output_cost_per_token: raw.completion_cost ?? (raw.is_free ? 0 : r.limits?.output_cost_per_token),
            };
          }
          if (res.model_id) r.model_id = res.model_id;
          syncFilterOpts();
          renderKpis();
          drawTable();
          toast(`모델 교체 완료: ${r.alias} → ${cleanModel(res.upstream)}`);
        } catch (e) { toast(e.message, true); anchor.disabled = false; }
      },
    });
  };
  const inlineSaveFallbacks = async (r, nextGeneral) => {
    if (!ME.admin || !r.model_id) return;
    try {
      await api('aliases/' + encodeURIComponent(r.model_id), { method: 'PATCH', body: { fallbacks: { general: nextGeneral } } });
      r.fallbacks = { ...(r.fallbacks || { general: [], context_window: [], content_policy: [] }), general: [...nextGeneral] };
      renderKpis();
      drawTable();
      toast(nextGeneral.length ? `폴백 저장: ${r.alias} → ${nextGeneral.join(' → ')}` : `폴백 해제: ${r.alias}`);
    } catch (e) { toast(e.message, true); }
  };

  const healthTag = hc => !hc ? h('span', { class: 'tag gray' }, '미점검') : hc.ok ? h('span', { class: 'tag good', title: fT(hc.at) }, `정상 ${fN(hc.latency_ms)}ms`) : h('span', { class: 'tag critical', title: fT(hc.at) }, '실패');

  const drawTable = () => {
    const sx = window.scrollX, sy = window.scrollY;
    const kw = qIn.value.trim().toLowerCase();
    const list = d.rows.filter(r => {
      if (srcSel.value && (r.source_id || '') !== srcSel.value) return false;
      if (vendSel.value && (r.vendor || '') !== vendSel.value) return false;
      if (kw && !(`${r.alias} ${r.upstream} ${r.clean_model} ${r.vendor_label} ${r.source_name} ${r.description}`.toLowerCase().includes(kw))) return false;
      return true;
    });
    put(tblBox, table([
      { label: '별칭 (게이트웨이 호출명)', render: r => h('div', {},
        h('div', { class: 'row-flex' }, h('b', {}, r.alias),
          r.mode && r.mode !== 'chat' ? h('span', { class: 'tag' }, r.mode) : null,
          h('button', { class: 'btn small', title: '호출 모델명 복사', onclick: (e) => { e.stopPropagation(); navigator.clipboard?.writeText(r.alias); toast(`복사 완료: ${r.alias}`); } }, '복사')),
        r.description ? h('div', { class: 'note' }, r.description) : null) },
      { label: '원 모델 (클릭 교체)', render: r => {
        const canEdit = ME.admin && r.model_id && r.source_kind !== 'virtual';
        const btn = h('button', {
          type: 'button', class: 'gp-tag', disabled: !canEdit,
          title: canEdit ? `${r.upstream} · 클릭해 모델 선택기 열기` : r.upstream,
          onclick: (e) => { e.stopPropagation(); inlineSwapModel(r, btn); },
        }, modelLogo(r.upstream, r.alias), h('span', { class: 'gp-tag-text' }, r.clean_model || r.upstream),
          canEdit ? h('span', { class: 'gp-caret' }, '▾') : null);
        return h('div', {}, btn, h('div', { class: 'note' }, `${r.source_name} · ${r.vendor_label}`));
      } },
      { label: '추론 · 파라미터', render: r => summarizeReasoningParams(r) },
      { label: '폴백 체인 (+ 추가 · 클릭 교체)', render: r => {
        const g = r.fallbacks?.general || [], cw = r.fallbacks?.context_window || [], cp = r.fallbacks?.content_policy || [];
        const canEdit = ME.admin && !!r.model_id;
        return h('div', {},
          renderFallbackTagChain({
            list: g, aliasByName, allAliasRows: d.rows, allSources: d.sources || [], selfAlias: r.alias, disabled: !canEdit, reorder: false,
            onChange: next => inlineSaveFallbacks(r, next),
          }),
          (cw.length || cp.length) ? h('div', { class: 'alias-tags', style: 'margin-top:4px' },
            cw.length ? h('span', { class: 'tag blue', title: '컨텍스트 초과: ' + cw.join(' → ') }, `컨텍스트 ${cw.length}`) : null,
            cp.length ? h('span', { class: 'tag warn', title: '콘텐츠 정책: ' + cp.join(' → ') }, `정책 ${cp.length}`) : null) : null);
      } },
      { label: '요청', num: true, render: r => fN(r.stats?.n || 0) },
      { label: '비용', num: true, render: r => fUSD(r.stats?.spend || 0) },
      { label: '점검', render: r => healthTag(r.health) },
      { label: '', render: r => h('div', { class: 'row-flex' },
        r.source_kind !== 'virtual' ? h('button', { class: 'btn small primary', disabled: !ME.admin || !r.model_id, onclick: () => openAliasModal({ mode: 'edit', item: r, allAliasRows: d.rows, allSources: d.sources || [], onDone: refreshInPlace }) }, '설정') : null,
        r.source_kind !== 'virtual' ? h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => openAliasModal({ mode: 'clone', item: r, allAliasRows: d.rows, allSources: d.sources || [], onDone: refreshInPlace }) }, '복제') : null,
        r.source_kind !== 'virtual' ? h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => check([r.alias]) }, '점검') : null,
        r.source_kind !== 'virtual' ? h('button', { class: 'btn small danger', disabled: !ME.admin || !r.model_id, onclick: () => delAlias(r) }, '삭제') : null) },
    ], list, { empty: '조건에 맞는 모델 별칭 없음' }));
    window.scrollTo(sx, sy);
  };
  qIn.addEventListener('input', drawTable);

  syncFilterOpts();
  renderKpis();
  put(view,
    pageHead('모델 별칭', '모델 태그 클릭으로 즉시 교체 · 폴백 + 클릭으로 연속 추가 · 설정에서 추론·상세 파라미터 편집', [
      rangeSel(st.hours, v => { setParams({ hours: v }); route(); }),
      h('button', { class: 'btn', onclick: async () => { toast('카탈로그 갱신 중'); try { cat = await loadAliasCatalog(true); toast(`갱신 완료: 모델 ${fN(cat.models.length)}개`); } catch (e) { toast(e.message, true); } } }, '카탈로그 갱신'),
      h('button', { class: 'btn', disabled: !ME.admin, onclick: () => confirmBox('전체 연결 점검', '모든 별칭에 짧은 실제 요청 1회씩 전송(유료 모델 비용 발생 가능)', '점검',
        () => check(d.rows.filter(r => r.source_kind !== 'virtual').map(r => r.alias)), false) }, '전체 점검'),
      h('button', { class: 'btn primary', disabled: !ME.admin, onclick: () => openAliasModal({ mode: 'create', allAliasRows: d.rows, allSources: d.sources || [], onDone: refreshInPlace }) }, '별칭 추가')]),
    d.error ? card('오류', h('div', {}, 'LiteLLM 모델 정보 조회 실패: ' + JSON.stringify(d.error))) : null,
    kpiWrap,
    card('등록된 모델 별칭', h('div', {},
      h('div', { class: 'filters', style: 'padding:10px 14px;border-bottom:1px solid var(--border)' }, qIn, srcSel, vendSel),
      tblBox), h('span', { class: 'note' }, '원 모델 태그 클릭 = GroupedPicker 즉시 교체 · 폴백 + 클릭 = 동일 선택기로 연속 추가'), true));
  drawTable();
};

// ------------------------------------------------------------ 모델 출처
ROUTES.sources = async (view, _, params) => {
  const st = { hours: params.hours || '168' };
  let [d, aliasData, catInit] = await Promise.all([api('sources' + qs(st)), api('aliases' + qs(st)), loadAliasCatalog(false).catch(() => null)]);
  let cat = catInit;
  let aliasRows = aliasData.rows || [];
  let aliasById = new Map(aliasRows.map(r => [r.model_id, r]));
  const KIND = { cloud_api: '클라우드 API', router: '외부 라우터', onprem: '온프렘', virtual: '내부 분기' };
  const bodyWrap = h('div');

  const refreshSourcesInPlace = async () => {
    const sx = window.scrollX, sy = window.scrollY;
    try {
      const [nd, na] = await Promise.all([api('sources' + qs(st)), api('aliases' + qs(st))]);
      d = nd; aliasData = na; aliasRows = na.rows || [];
      aliasById = new Map(aliasRows.map(r => [r.model_id, r]));
      renderBody();
      window.scrollTo(sx, sy);
    } catch (e) { toast(e.message, true); }
  };

  const check = async (models) => {
    toast(`연결 점검 중: ${models.length}개 모델`);
    try {
      const r = await api('sources/check', { method: 'POST', body: { models } });
      const nowIso = new Date().toISOString();
      const map = new Map((r.results || []).map(x => [x.model, { ok: !!x.ok, latency_ms: x.latency_ms, at: nowIso }]));
      for (const s0 of d.sources) for (const m of s0.models) if (map.has(m.model)) m.health = map.get(m.model);
      const sx = window.scrollX, sy = window.scrollY;
      renderBody();
      window.scrollTo(sx, sy);
      toast(`점검 완료: 정상 ${r.results.filter(x => x.ok).length} / ${r.results.length}`);
    } catch (e) { toast(e.message, true); }
  };
  const refreshOrcaCatalog = async () => {
    toast('통합 카탈로그 갱신 중');
    try {
      cat = await loadAliasCatalog(true);
      const msg = `카탈로그 갱신 완료: 제공사 ${fN(cat.sources.length)}곳 · 모델 ${fN(cat.models.length)}개`;
      toast(cat.warning ? `${msg} (${cat.warning})` : msg, !!cat.warning && !cat.models.length);
    } catch (e) { toast(e.message, true); }
  };
  const deleteAliasModel = (m) => {
    confirmBox('별칭 삭제', `별칭 "${m.model}" (${cleanModel(m.upstream) || '-'}) 삭제. LiteLLM 등록 및 폴백 제거`, '삭제', async () => {
      try {
        await api('aliases/' + encodeURIComponent(m.model_id), { method: 'DELETE' });
        for (const s0 of d.sources) s0.models = s0.models.filter(x => x.model_id !== m.model_id);
        aliasRows = aliasRows.filter(x => x.model_id !== m.model_id);
        aliasById.delete(m.model_id);
        const sx = window.scrollX, sy = window.scrollY;
        renderBody();
        window.scrollTo(sx, sy);
        toast(`별칭 삭제 완료: ${m.model}`);
      } catch (e) { toast(e.message, true); }
    }, true);
  };
  const healthTag = hc => !hc ? h('span', { class: 'tag gray' }, '점검 기록 없음') : hc.ok ? h('span', { class: 'tag good', title: fT(hc.at) }, `정상 ${fN(hc.latency_ms)}ms · ${fAgo(hc.at)}`) : h('span', { class: 'tag critical', title: fT(hc.at) }, `실패 · ${fAgo(hc.at)}`);
  const editSrc = (s0) => {
    const f = Object.fromEntries(['name', 'credential_ref', 'route_desc', 'note', 'match_provider', 'match_api_base'].map(k => [k, h('input', { type: 'text', value: s0[k] || '' })]));
    openModal(`출처 수정: ${s0.name}`, [field('이름', f.name), field('인증값 보관 위치', f.credential_ref, '값 자체가 아닌 위치만 기록'), field('연결 경로', f.route_desc), field('메모', f.note),
      field('판정: 공급자 정규식', f.match_provider), field('판정: api_base 정규식', f.match_api_base)],
      [h('button', { class: 'btn', onclick: closeModal }, '취소'), h('button', { class: 'btn primary', onclick: async () => {
        const body = Object.fromEntries(Object.entries(f).map(([k, i]) => [k, i.value || null]));
        try { await api('sources/' + encodeURIComponent(s0.id), { method: 'PATCH', body }); closeModal(); toast('저장 완료'); await refreshSourcesInPlace(); } catch (e) { toast(e.message, true); }
      } }, '저장')]);
  };
  const renderBody = () => put(bodyWrap,
    d.error ? card('오류', h('div', {}, 'LiteLLM 모델 정보 조회 실패: ' + JSON.stringify(d.error))) : null,
    h('div', { class: 'kpis' }, ...d.sources.map(s0 => kpi(h('span', {}, h('span', { class: 'dot', style: `background:${SRC_COLOR[s0.id] || 'var(--s-other)'}` }), s0.name),
      fN(s0.totals.n) + '건', `모델 ${s0.models.length} · 토큰 ${fN(s0.totals.tokens)} · ${fUSD(s0.totals.spend)} · 실패 ${fN(s0.totals.fail)}`))),
    ...d.sources.map(s0 => {
      const canManage = s0.kind !== 'virtual';
      return card(h('span', {}, h('span', { class: 'dot', style: `background:${SRC_COLOR[s0.id] || 'var(--s-other)'}` }), s0.name, ' ', s0.kind ? h('span', { class: 'tag' }, KIND[s0.kind] || s0.kind) : null),
        h('div', {},
          s0.id ? kv([['연결 경로', s0.route_desc], ['인증값 보관 위치', s0.credential_ref], ['판정 기준', [s0.match_provider && `공급자 ~ ${s0.match_provider}`, s0.match_api_base && `api_base ~ ${s0.match_api_base}`].filter(Boolean).join(' · ')], ['메모', s0.note]]) : null,
          table([{ label: '별칭', render: m => h('b', {}, m.model) }, { label: '실제 모델', render: m => {
            const canSwap = canManage && ME.admin && m.model_id;
            const btn = h('button', {
              type: 'button', class: 'gp-tag', disabled: !canSwap, title: m.upstream,
              onclick: async (e) => {
                e.stopPropagation();
                if (!canSwap) return;
                if (!cat) { try { cat = await loadAliasCatalog(false); } catch (err) { toast(err.message, true); return; } }
                const data = buildModelPickerData(cat);
                openGroupedPicker(btn, {
                  ...data, value: s0.id && m.upstream ? `${s0.id}::${m.upstream}` : m.upstream, allowCustom: true,
                  ariaLabel: `${m.model} 원 모델 교체`,
                  onRefresh: async () => { cat = await loadAliasCatalog(true); return buildModelPickerData(cat); },
                  onSelect: async (val, pickedItem, kind) => {
                    const body = kind === 'custom'
                      ? { source_id: s0.id || 'orca-router', upstream: val }
                      : { catalog_id: pickedItem.raw.catalog_id, source_id: pickedItem.raw.source_id, upstream: pickedItem.raw.upstream, api_base: pickedItem.raw.api_base || undefined };
                    try {
                      const res = await api('aliases/' + encodeURIComponent(m.model_id), { method: 'PATCH', body });
                      toast(`모델 교체 완료: ${m.model} → ${cleanModel(res.upstream)}`);
                      await refreshSourcesInPlace();
                    } catch (err) { toast(err.message, true); }
                  },
                });
              },
            }, modelLogo(m.upstream, m.model), h('span', { class: 'gp-tag-text' }, cleanModel(m.upstream)), canSwap ? h('span', { class: 'gp-caret' }, '▾') : null);
            return btn;
          } }, { label: 'api_base', cls: 'mono', render: m => m.api_base || '(공급자 기본)' },
            { label: '최대 입력', num: true, render: m => fN(m.max_input) }, { label: '요청', num: true, render: m => fN(m.stats?.n || 0) },
            { label: '실패율', num: true, render: m => failRate(m.stats?.fail || 0, m.stats?.n || 0) }, { label: '토큰', num: true, render: m => fN(m.stats?.tokens || 0) },
            { label: '중앙 응답', num: true, render: m => fSec(m.stats?.p50) }, { label: '마지막 사용', render: m => m.stats?.last ? fAgo(m.stats.last) : '-' },
            { label: '연결 점검', render: m => healthTag(m.health) },
            { label: '', render: m => h('div', { class: 'row-flex' },
              canManage ? h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => check([m.model]) }, '점검') : null,
              canManage ? h('button', { class: 'btn small primary', disabled: !ME.admin || !m.model_id, onclick: () => openAliasModal({ mode: 'edit', item: aliasById.get(m.model_id) || { model_id: m.model_id, alias: m.model, upstream: m.upstream, api_base: m.api_base, source_id: s0.id }, allAliasRows: aliasRows, allSources: aliasData.sources || d.sources || [], onDone: refreshSourcesInPlace }) }, '설정') : null,
              canManage ? h('button', { class: 'btn small danger', disabled: !ME.admin || !m.model_id, onclick: () => deleteAliasModel(m) }, '삭제') : null,
              h('button', { class: 'btn small', onclick: () => openDrawer('모델 ' + m.model, [{ label: '모델 정보 원문', render: () => jsonView(m.raw, { name: 'model-' + m.model, openDepth: 1 }) },
                { label: '마지막 점검 원문', render: () => jsonView(m.health || {}, { name: 'health-' + m.model, openDepth: 3 }) }]) }, '원문')) }],
            s0.models)),
        h('div', { class: 'row-flex' },
          s0.id === 'orca-router' ? h('button', { class: 'btn small', onclick: refreshOrcaCatalog }, '카탈로그 새로고침') : null,
          canManage ? h('button', { class: 'btn small primary', disabled: !ME.admin, onclick: () => openAliasModal({ mode: 'create', defaultSourceId: s0.id || '', allAliasRows: aliasRows, allSources: aliasData.sources || d.sources || [], onDone: refreshSourcesInPlace }) }, '별칭 추가') : null,
          s0.id ? h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => editSrc(s0) }, '출처 정보 수정') : null,
          canManage && s0.models.length ? h('button', { class: 'btn small', disabled: !ME.admin, onclick: () => check(s0.models.map(m => m.model)) }, '이 출처 점검') : null), true);
    }),
    h('div', { class: 'note' }, '연결 점검 = LiteLLM /health?model= 실제 호출 · 모델 태그 클릭으로 즉시 교체 가능'));

  put(view, pageHead('모델 출처', 'LiteLLM 모델을 공급 경로(클라우드 API·외부 라우터·온프렘)별로 묶어 상태·사용량·연결 확인', [
      rangeSel(st.hours, v => { setParams({ hours: v }); route(); }),
      h('a', { class: 'btn', href: '#/aliases' }, '별칭 통합 관리'),
      h('button', { class: 'btn', disabled: !ME.admin, onclick: () => confirmBox('전체 연결 점검', '출처별 모든 모델에 짧은 실제 요청 1회씩 전송(유료 모델 비용 발생 가능)', '점검',
        () => check(d.sources.flatMap(s0 => s0.kind === 'virtual' ? [] : s0.models.map(m => m.model))), false) }, '전체 연결 점검')]),
    bodyWrap);
  renderBody();
};
ROUTES.models = (v) => { location.hash = '#/aliases'; };

// ------------------------------------------------------------ 폴백 구조
ROUTES.fallbacks = async (view, _, params) => {
  const st = { days: params.days || '30', tab: params.tab || 'diagram' };
  const [d, aliasData] = await Promise.all([api('fallbacks' + qs({ days: st.days })), api('aliases?hours=168').catch(() => ({ rows: [] }))]);
  const aliasRows = aliasData.rows || [];
  const aliasByName = new Map(aliasRows.map(r => [r.alias, r]));
  const srcName = id => (d.sources.find(x => x.id === id) || {}).name || '미분류';
  const obs = (a, b) => d.observed.find(o => o.src === a && o.dst === b);
  const kpiWrap = h('div', { class: 'kpis' });
  const renderFbKpis = () => put(kpiWrap,
    kpi('폴백 규칙', fN(d.chains.length)), kpi('재시도', fN(d.settings.num_retries)), kpi('최대 폴백 단계', fN(d.settings.max_fallbacks)),
    kpi('실제 폴백 발생', fN(d.observed.reduce((a, b) => a + b.n, 0)), `최근 ${st.days}일`));
  const saveChain = async (originAlias, nextChain) => {
    const rec = aliasByName.get(originAlias);
    if (!ME.admin || !rec?.model_id) return;
    try {
      await api('aliases/' + encodeURIComponent(rec.model_id), { method: 'PATCH', body: { fallbacks: { general: nextChain } } });
      const idx = d.chains.findIndex(c => c.model === originAlias);
      if (nextChain.length) {
        if (idx >= 0) d.chains[idx].chain = [...nextChain];
        else d.chains.push({ model: originAlias, chain: [...nextChain] });
      } else if (idx >= 0) {
        d.chains.splice(idx, 1);
      }
      if (rec.fallbacks) rec.fallbacks.general = [...nextChain];
      renderFbKpis();
      const sx = window.scrollX, sy = window.scrollY;
      draw(false);
      window.scrollTo(sx, sy);
      toast(nextChain.length ? `폴백 저장: ${originAlias} → ${nextChain.join(' → ')}` : `폴백 해제: ${originAlias}`);
    } catch (e) { toast(e.message, true); }
  };
  const node = (m, sub, extra = null) => {
    const sid = d.source_of[m], pr = d.primary[m], rec = aliasByName.get(m);
    return h('div', { class: 'fb-node', title: rec ? `${m} (${rec.clean_model || cleanModel(rec.upstream)})` : m },
      h('div', { class: 'fb-name row-flex', style: 'justify-content:space-between;flex-wrap:nowrap' },
        h('span', { class: 'lf-m' }, modelLogo(rec?.upstream, m), h('b', {}, m)),
        extra),
      rec?.clean_model ? h('div', { class: 'fb-meta mono' }, rec.clean_model) : null,
      h('div', { class: 'fb-meta' }, h('span', { class: 'dot', style: `background:${SRC_COLOR[sid] || 'var(--s-other)'}` }), srcName(sid)),
      sub !== false ? h('div', { class: 'fb-meta' }, pr ? `요청 ${fN(pr.n)} · 실패 ${fN(pr.fail)}` : '요청 없음') : null);
  };
  const arrow = (label, hot) => h('div', { class: 'fb-arrow' + (hot ? ' hot' : '') }, h('div', { class: 'fb-arrow-label' }, label || ''), h('div', { class: 'fb-line' }));
  const chainRow = (origin, chain) => {
    const canEdit = ME.admin && !!aliasByName.get(origin)?.model_id;
    const parts = [node(origin)];
    chain.forEach((m, i) => {
      const o = obs(origin, m);
      const rmBtn = canEdit ? h('button', { type: 'button', class: 'gp-fb-act', title: '폴백 제거', onclick: e => { e.stopPropagation(); saveChain(origin, chain.filter((_, j) => j !== i)); } }, '×') : null;
      const nd = node(m, true, rmBtn);
      if (canEdit) {
        nd.style.cursor = 'pointer';
        nd.onclick = () => {
          const data = buildFallbackPickerData(aliasRows, { selfAlias: origin, exclude: chain, allowValue: m, allSources: aliasData.sources || d.sources || [] });
          openGroupedPicker(nd, {
            ...data, value: m, ariaLabel: '폴백 교체', searchPlaceholder: '교체할 폴백 별칭·원 모델 검색',
            onSelect: val => { if (!val || val === m) return; const n = [...chain]; n[i] = val; saveChain(origin, n); },
          });
        };
      }
      parts.push(arrow(`${i + 1}차 폴백${o ? ` · 실제 ${fN(o.n)}회` : ''}`, !!o), nd);
    });
    if (canEdit) {
      const addBtn = h('button', {
        type: 'button', class: 'gp-tag-add', style: 'height:32px;padding:0 10px', title: '다음 폴백 단계 추가',
        onclick: () => {
          const data = buildFallbackPickerData(aliasRows, { selfAlias: origin, exclude: chain, allSources: aliasData.sources || d.sources || [] });
          openGroupedPicker(addBtn, {
            ...data, value: '', ariaLabel: '폴백 추가', searchPlaceholder: '추가할 폴백 별칭·원 모델 검색',
            onSelect: val => { if (!val || chain.includes(val)) return; saveChain(origin, [...chain, val]); },
          });
        },
      }, '+');
      parts.push(arrow(`${chain.length + 1}차`, false), addBtn);
    }
    return h('div', { class: 'fb-row' }, parts);
  };
  const buildGroups = () => {
    const gMap = {};
    d.chains.forEach(c => { const g = d.source_of[c.model] || ''; (gMap[g] = gMap[g] || []).push(c); });
    return gMap;
  };
  const live = makeLive({ fb: params.fb === '1', onFilter: () => liveParams() });
  live.auto = params.auto !== '0';
  const liveDraw = () => live.refresh();
  const liveArm = () => {
    clearInterval(refreshTimer);
    if (live.auto) refreshTimer = setInterval(() => {
      if (canAutoPoll() && live.el.isConnected && $('#drawer').classList.contains('hidden')) liveDraw().catch(() => { });
    }, 10000);
  };
  const liveParams = () => setParams({ ...st, fb: live.fb ? '1' : '', auto: live.auto ? '' : '0' });
  const liveCardEl = live.card(
    h('label', {}, h('input', { type: 'checkbox', checked: live.auto, onchange: e => { live.auto = e.target.checked; liveParams(); liveArm(); } }), '10초 자동 갱신'),
    h('button', { class: 'btn', onclick: () => liveDraw().catch(err => toast(err.message, true)) }, '새로 고침'));
  const diagram = () => h('div', {},
    liveCardEl,
    ...Object.entries(buildGroups()).map(([g, cs]) => card(h('span', {}, '원 모델 출처: ', h('span', { class: 'dot', style: `background:${SRC_COLOR[g] || 'var(--s-other)'}` }), srcName(g || null)),
      h('div', { class: 'fb-wrap' }, cs.map(c => chainRow(c.model, c.chain))))),
    ...d.auto.map(a => card(h('span', {}, '자동 라우터 분기: ', h('b', {}, a.model), ' ', h('span', { class: 'tag' }, `분류기 ${a.classifier || '-'}`)),
      h('div', { class: 'fb-wrap' }, Object.entries(a.tiers || {}).map(([tier, m]) => {
        const c = d.chains.find(x => x.model === m);
        return h('div', { class: 'fb-row' }, node(a.model, false), arrow(`난이도 ${tier}`), node(m), ...(c ? c.chain.flatMap((fm, i) => { const o = obs(m, fm); return [arrow(`${i + 1}차 폴백${o ? ` · 실제 ${fN(o.n)}회` : ''}`, !!o), node(fm)]; }) : [h('div', { class: 'fb-end' }, '폴백 없음')]));
      })))),
    h('div', { class: 'note' }, '화살표 = 원 모델 실패 시 다음 모델로 재요청. 굵은 화살표 = 기간 내 실제 발생. 모델 색 점 = 출처'));
  const settings = () => h('div', {},
    card('공통 설정', kv([['재시도 횟수(num_retries)', fN(d.settings.num_retries)], ['최대 폴백 단계(max_fallbacks)', fN(d.settings.max_fallbacks)],
      ['쿨다운 전 허용 실패(allowed_fails)', fN(d.settings.allowed_fails)], ['쿨다운 시간(초)', fN(d.settings.cooldown_time)], ['요청 제한 시간(초)', fN(d.settings.timeout)],
      ['분배 방식', d.settings.routing_strategy], ['문맥 길이 초과 폴백', JSON.stringify(d.context_window_fallbacks ?? '없음')], ['콘텐츠 정책 폴백', JSON.stringify(d.content_policy_fallbacks ?? '없음')]]), null, true),
    card('모델 그룹별 재시도 정책', table([{ label: '모델 그룹', render: r => h('b', {}, r[0]) },
      ...['TimeoutErrorRetries', 'RateLimitErrorRetries', 'BadRequestErrorRetries', 'InternalServerErrorRetries', 'AuthenticationErrorRetries', 'ContentPolicyViolationErrorRetries'].map(k =>
        ({ label: k.replace('ErrorRetries', ''), num: true, render: r => r[1][k] ?? '-' }))], Object.entries(d.model_group_retry_policy || {}), { empty: '개별 재시도 정책 없음' }), null, true));
  const observed = () => card(`실제 폴백 발생 (최근 ${st.days}일)`, table([{ label: '원 모델', render: r => h('b', {}, r.src) }, { label: '실제 응답 모델', render: r => h('b', {}, r.dst) },
    { label: '응답 출처', render: r => srcTag(d.source_of[r.dst], d.sources) }, { label: '건수', render: r => rankBar(r.n, d.observed[0]?.n) },
    { label: '성공', num: true, render: r => fN(r.ok) }, { label: '실패', num: true, render: r => fN(r.fail) }, { label: '마지막', render: r => fT(r.last) }],
    d.observed, { onRow: r => location.hash = '#/requests' + qs({ hours: String(st.days * 24), fallback: `${r.src}>${r.dst}` }), empty: '폴백 발생 없음' }), null, true);
  const body = h('div');
  const draw = (fetchLive = true) => {
    liveParams(); put(body, { diagram, settings, observed, raw: () => jsonView(d.raw, { name: 'router-settings', openDepth: 2 }) }[st.tab]());
    if (st.tab === 'diagram') {
      if (fetchLive) liveDraw().catch(err => put(live.el, h('div', { class: 'empty' }, '조회 오류: ' + err.message)));
      liveArm();
    } else clearInterval(refreshTimer);
  };
  renderFbKpis();
  put(view, pageHead('폴백 구조', 'LiteLLM 라우터 설정(/router/settings)의 폴백 순서와 실제 발생 기록', [
      sel('기간', [['7', '7일'], ['30', '30일'], ['90', '90일']], st.days, v => { st.days = v; liveParams(); route(); }, { all: null })]),
    kpiWrap,
    h('div', { class: 'filters' }, h('div', { class: 'seg' }, [['diagram', '구조도'], ['observed', '발생 기록'], ['settings', '재시도·설정'], ['raw', '원문']].map(([k, t]) =>
      h('button', { class: st.tab === k ? 'on' : '', onclick: e => { st.tab = k; segOn(e); draw(); } }, t)))), body);
  draw();
};

// ------------------------------------------------------------ ACP 세션 (acpx 세션 파일 색인)
// 턴(프롬프트 1회와 응답) = 한 줄. 새 턴은 맨 위에 쌓이고, 진행 중 턴은 끝나면 그 줄이 바뀜
const ACP_ST = { running: ['i-run', '진행 중', 'run'], completed: ['i-ok', '완료', 'ok'] };
function acpStatus(st) { const [ic, label, cls] = ACP_ST[st] || ['i-fail', st === 'cancelled' || st === 'canceled' ? '취소' : '실패', 'fail']; return h('span', { class: 'lf-st ' + cls, title: label }, icon(ic, 'ic'), h('span', { class: 'lf-st-t' }, label)); }
function acpCaller(r) {   // 부른 쪽: 사람(계정)·에이전트(로고)·스크립트, 기록이 없으면 '기록 없음'
  if (!r.caller_kind) return h('span', { class: 'lf-agent muted', title: 'acpx 감싸기 설치 전 실행이라 부른 쪽 기록 없음' }, icon('users', 'ic lg'), '기록 없음');
  const tip = [r.caller_via && '판정: ' + r.caller_via, r.caller_session && '세션: ' + r.caller_session, r.ssh_from && 'SSH: ' + r.ssh_from].filter(Boolean).join(' · ');
  if (r.caller_kind === 'human') return h('span', { class: 'lf-agent', title: tip }, icon('users', 'ic lg'), h('span', {}, r.caller_name), r.ssh_from ? h('span', { class: 'tag' }, 'SSH') : null);
  if (r.caller_kind === 'agent') return h('span', { class: 'lf-agent', title: tip }, logo(r.caller_name, AGENT_LOGO, 'users'), h('span', {}, r.caller_name));
  return h('span', { class: 'lf-agent', title: tip }, icon('system', 'ic lg'), h('span', {}, r.caller_name));
}
function acpTarget(r) { return h('span', { class: 'lf-agent' }, logo(r.agent, AGENT_LOGO, 'users'), h('span', {}, r.agent)); }
function acpWho(r) { return h('span', { class: 'acp-who' }, acpCaller(r), icon('i-to', 'ic lf-to'), acpTarget(r)); }
function acpWhoBack(r) { return h('span', { class: 'acp-who' }, acpTarget(r), icon('i-to', 'ic lf-to'), acpCaller(r)); }   // 답장: 대상 → 부른 쪽
function openAcpSession(host, rid) {
  openDrawer('ACP 세션 ' + rid, [{ label: '대화', render: async () => {
    const { session: s, turns } = await api(`acp/sessions/${encodeURIComponent(host)}/${encodeURIComponent(rid)}`);
    return h('div', {},
      kv([['에이전트', h('span', { class: 'lf-agent' }, logo(s.agent, AGENT_LOGO, 'users'), s.agent)], ['세션 이름', s.name || '기본 세션'], ['제목', s.title],
        ['작업 폴더', h('span', { class: 'mono' }, s.cwd)], ['모델', s.model], ['PC', s.host], ['생성', fT(s.created_at)], ['마지막 사용', fT(s.last_used_at)],
        ['상태', s.closed ? '닫힘' : '열림'], ['어댑터 명령', h('span', { class: 'mono' }, s.agent_command)]]),
      ...turns.map(t => h('div', { class: 'acp-turn' },
        h('div', { class: 'acp-turn-head' }, h('b', {}, `턴 ${t.seq}`), acpStatus(t.status), acpWho({ ...t, agent: s.agent }), h('span', { class: 'muted' }, fT(t.started_at || t.ended_at)),
          t.model ? h('span', { class: 'lf-m' }, logo(t.model, MODEL_LOGO, 'models'), t.model) : null,
          t.tokens != null ? h('span', { class: 'muted' }, `토큰 ${fN(t.tokens)}`) : null,
          t.tools ? h('span', { class: 'muted' }, '도구 ' + t.tools.join(', ')) : null),
        h('div', { class: 'blk-user' }, t.prompt || '(프롬프트 없음)'),
        t.reply ? h('div', { class: 'blk-text acp-reply' }, t.reply) : null,
        t.error ? h('div', { class: 'lf-err acp-err' }, t.error) : null)));
  } }]);
}
ROUTES.acp = async (view, _, params) => {
  const st = { hours: params.hours || '24', auto: params.auto !== '0', status: params.status || '' };
  const MAX = 60;
  const feed = { ids: null, sig: {}, body: h('div', { class: 'lf-body' }), stamp: h('span', { class: 'note' }) };
  const head = h('div', { class: 'lf-row lf-headrow' }, ['시각', '구분', '보낸 쪽 → 받는 쪽', '세션', '내용', '도구', '소요', '토큰'].map((x, i) => h('span', { class: i >= 6 ? 'num' : '' }, x)));
  // 턴 하나 = 두 줄: ① 요청(부른 쪽 → 대상, 프롬프트) ② 답장(대상 → 부른 쪽, 결과·소요·토큰). 진행 중이면 답장 줄은 '답장 대기'
  const pair = (r, fresh) => {
    const fail = r.status !== 'running' && r.status !== 'completed', run = r.status === 'running';
    const sess = h('span', { title: r.title || '' }, r.session_name || h('span', { class: 'muted' }, '기본'), h('span', { class: 'muted' }, ` #${r.seq}`));
    const kind = (ic, label, cls) => h('span', { class: 'lf-st ' + cls }, icon(ic, 'ic'), h('span', { class: 'lf-st-t' }, label));
    const replyText = fail ? h('span', { class: 'lf-err', style: 'margin-left:0' }, clip(r.error || '실패', 160))
      : run ? h('span', { class: 'muted' }, '답장 대기 중')
      : r.reply ? h('span', { class: 'acp-r' }, clip(r.reply, 200)) : h('span', { class: 'muted' }, '답장 내용 기록 없음');
    return h('div', { class: 'acp-pair' + (fresh ? ' fresh' : ''), 'data-id': r.request_id, title: r.cwd || '',
        onclick: r.record_id ? () => openAcpSession(r.host, r.record_id) : null },
      h('div', { class: 'lf-row req' },
        h('span', { class: 'lf-time', title: r.observed ? '색인기가 처음 본 시각' : '' }, fT(r.started_at || r.at, false)),
        kind('i-req', '요청', 'req'), acpWho(r), sess,
        h('span', { class: 'acp-r acp-prompt' }, clip(r.prompt, 200) || h('span', { class: 'muted' }, '(프롬프트 없음)')),
        h('span', { class: 'muted' }, ''), h('span', { class: 'num' }, ''), h('span', { class: 'num' }, '')),
      h('div', { class: 'lf-row rep' + (fail ? ' fail' : '') },
        h('span', { class: 'lf-time' }, r.ended_at ? fT(r.ended_at, false) : run ? '' : '-'),
        run ? kind('i-run', '대기', 'run') : fail ? kind('i-fail', '답장 실패', 'fail') : kind('i-rep', '답장', 'ok'),
        acpWhoBack(r), sess.cloneNode(true), replyText,
        h('span', { title: (r.tools || []).join(', ') }, r.tool_calls ? h('span', { class: 'lf-tools' }, icon('i-tool', 'ic'), fN(r.tool_calls)) : h('span', { class: 'muted' }, '-')),
        h('span', { class: 'num' }, r.duration_s != null ? fSec(r.duration_s) : '-'),
        h('span', { class: 'num' }, r.tokens != null ? fN(r.tokens) : '-')));
  };
  const row = pair;
  const kpis = h('div');
  const refresh = async () => {
    const [o, res] = await Promise.all([api('acp/overview' + qs({ hours: st.hours })), api('acp/turns' + qs({ hours: st.hours, status: st.status, limit: MAX }))]);
    const k = o.kpi;
    put(kpis, h('div', { class: 'kpis' }, kpi('턴', fN(k.turns)), kpi('진행 중', fN(k.running)), kpi('완료', fN(k.completed)), kpi('실패', fN(k.failed)),
      kpi('도구 호출', fN(k.tool_calls)), kpi('토큰', fN(k.tokens)), kpi('세션', fN(k.sessions), `열림 ${fN(k.open_sessions)}`)));
    const first = feed.ids == null;
    if (first) { feed.ids = new Set(); feed.sig = {}; put(feed.body); }
    const sigOf = r => `${r.status}|${r.tokens}|${r.tool_calls}|${r.reply}|${r.error}`;
    const fresh = [];
    for (const r of res.rows) {
      if (!feed.ids.has(r.request_id)) { fresh.push(r); continue; }
      if (feed.sig[r.request_id] !== sigOf(r)) {   // 진행 중이던 턴이 끝나는 등 내용이 바뀐 줄은 제자리에서 교체
        const old = feed.body.querySelector(`[data-id="${CSS.escape(r.request_id)}"]`);
        if (old) old.replaceWith(row(r, true)); feed.sig[r.request_id] = sigOf(r);
      }
    }
    for (const r of fresh.reverse()) { feed.ids.add(r.request_id); feed.sig[r.request_id] = sigOf(r); feed.body.prepend(row(r, !first)); }
    while (feed.body.children.length > MAX) { feed.ids.delete(feed.body.lastElementChild.dataset.id); feed.body.lastElementChild.remove(); }
    if (!feed.body.children.length) put(feed.body, h('div', { class: 'empty' }, st.status ? '조건에 맞는 턴 없음' : 'ACP 턴 기록 없음'));
    else feed.body.querySelector(':scope > .empty')?.remove();
    const ix = o.indexer || {};
    put(feed.stamp, ix.ok === false ? h('span', { class: 'tag critical' }, ix.error) : `${o.host} · 세션 파일 색인 ${fAgo(ix.at)} · 갱신 ${fT(res.server_now, false)}`);
  };
  const sessions = h('div');
  const drawSessions = async () => {
    const d = await api('acp/sessions');
    put(sessions, table([
      { label: '부른 쪽', render: r => arr(r.callers).length ? h('span', { class: 'acp-callers' }, arr(r.callers).map(c => h('span', { class: 'lf-agent' }, logo(c, AGENT_LOGO, 'users'), c))) : h('span', { class: 'muted' }, '기록 없음') },
      { label: '대상 에이전트', render: r => h('span', { class: 'lf-agent' }, logo(r.agent, AGENT_LOGO, 'users'), r.agent) },
      { label: '세션', render: r => h('b', {}, r.name || '기본') }, { label: '제목', render: r => r.title || h('span', { class: 'muted' }, '-') },
      { label: '작업 폴더', cls: 'cmd', render: r => clip(r.cwd, 70) }, { label: '모델', key: 'model' },
      { label: '턴', num: true, render: r => fN(r.turns) }, { label: '실패', num: true, render: r => r.failed ? h('span', { class: 'tag critical' }, fN(r.failed)) : '0' },
      { label: '마지막 사용', cls: 'nowrap', render: r => fT(r.last_used_at) },
      { label: '상태', render: r => r.closed ? h('span', { class: 'tag' }, '닫힘') : h('span', { class: 'tag good' }, '열림') }],
      d.rows, { onRow: r => openAcpSession(r.host, r.record_id), empty: 'ACP 세션 없음' }));
  };
  const save = () => setParams({ hours: st.hours, status: st.status, auto: st.auto ? '' : '0' });
  const reset = () => { feed.ids = null; save(); Promise.all([refresh(), drawSessions()]).catch(e => toast(e.message, true)); };
  put(view,
    pageHead('ACP 세션', 'acpx(Agent Client Protocol 클라이언트)로 실행한 에이전트 세션과 턴 기록', [
      rangeSel(st.hours, v => { st.hours = v; reset(); }),
      h('label', {}, h('input', { type: 'checkbox', checked: st.auto, onchange: e => { st.auto = e.target.checked; save(); arm(); } }), '10초 자동 갱신'),
      h('button', { class: 'btn', onclick: () => Promise.all([refresh(), drawSessions()]).catch(e => toast(e.message, true)) }, '새로 고침')]),
    kpis,
    card(h('span', { class: 'lv-title' }, icon('i-live', 'ic'), '턴 기록'), h('div', { class: 'lf acp' }, head, feed.body),
      h('div', { class: 'row-flex' }, feed.stamp, h('div', { class: 'seg' }, [['', '전체'], ['running', '진행 중'], ['failed', '실패']].map(([v, tx]) =>
        h('button', { class: st.status === v ? 'on' : '', onclick: e => { st.status = v; segOn(e); reset(); } }, tx)))), true),
    card('세션 목록', sessions, h('span', { class: 'note' }, '원천: 각 PC의 ~/.acpx/sessions (읽기 전용 색인)'), true));
  const arm = () => { clearInterval(refreshTimer); if (st.auto) refreshTimer = setInterval(() => {
    if (canAutoPoll() && $('#drawer').classList.contains('hidden')) Promise.all([refresh(), drawSessions()]).catch(() => { }); }, 10000); };
  await Promise.all([refresh(), drawSessions()]); arm();
};

// ------------------------------------------------------------ A2A 브리지 작업
// 원천: a2a-bridge(127.0.0.1:4600)가 console.a2a_task/a2a_turn에 직접 적재.
// 게이트웨이(SpendLogs)에 안 남는 구독 로그인 에이전트(claude·agy)까지 여기서 통합 확인.
const A2A_STATE = { submitted: ['', '접수'], working: ['warn', '실행 중'], completed: ['good', '완료'], failed: ['critical', '실패'], canceled: ['gray', '취소'] };
const ROUTE_LABEL = { gateway: '게이트웨이', subscription: '구독' };
ROUTES.a2a = async (view, _, params) => {
  const st = { hours: params.hours || '168', agent: params.agent || '', status: params.status || '' };
  const kpis = h('div'), body = h('div'), byAgent = h('div');
  const save = () => setParams({ hours: st.hours, agent: st.agent, status: st.status });
  const refresh = async () => {
    const [o, t] = await Promise.all([
      api('a2a/overview' + qs({ hours: st.hours })),
      api('a2a/tasks' + qs({ hours: st.hours, agent: st.agent, status: st.status, limit: 200 }))]);
    const k = o.kpi;
    put(kpis, h('div', { class: 'kpis' },
      kpi('작업', fN(k.tasks)), kpi('완료', fN(k.completed)), kpi('진행 중', fN(k.working)),
      kpi('실패', fN(k.failed)), kpi('게이트웨이', fN(k.gateway_tasks)), kpi('구독', fN(k.subscription_tasks)),
      kpi('평균 소요', k.avg_ms ? fSec(k.avg_ms / 1000) : '-'), kpi('토큰', fN(k.tokens))));
    put(byAgent, table([
      { label: '에이전트', render: r => h('b', {}, r.agent) },
      { label: '과금 경로', render: r => h('span', { class: 'tag' }, ROUTE_LABEL[r.billing_route] || r.billing_route) },
      { label: '작업', num: true, render: r => fN(r.tasks) },
      { label: '완료', num: true, render: r => fN(r.completed) },
      { label: '실패', num: true, render: r => r.failed ? h('span', { class: 'tag critical' }, fN(r.failed)) : '0' },
      { label: '평균 소요', num: true, render: r => r.avg_ms ? fSec(r.avg_ms / 1000) : '-' }],
      o.agents, { empty: 'A2A 작업 기록 없음' }));
    put(body, table([
      { label: '시작', cls: 'nowrap', render: r => fT(r.created_at) },
      { label: '에이전트', render: r => h('b', {}, r.agent) },
      { label: '상태', render: r => { const [c, tx] = A2A_STATE[r.status] || ['', r.status]; return h('span', { class: 'tag ' + c }, tx); } },
      { label: '경로', render: r => h('span', { class: 'tag' }, ROUTE_LABEL[r.billing_route] || r.billing_route) },
      { label: '요청', cls: 'cmd', render: r => clip(r.prompt, 90) },
      { label: '결과', cls: 'cmd', render: r => r.error ? h('span', { class: 'lf-err' }, clip(r.error, 80)) : clip(r.output, 90) || h('span', { class: 'muted' }, '-') },
      { label: '소요', num: true, render: r => r.duration_ms != null ? fSec(r.duration_ms / 1000) : '-' },
      { label: '호출자', render: r => h('span', { class: 'muted' }, clip(r.caller, 24) || '-') }],
      t.rows, { empty: 'A2A 작업 없음' }));
  };
  put(view,
    pageHead('A2A 작업', 'a2a-bridge(127.0.0.1:4600)로 들어온 에이전트 작업 — 게이트웨이·구독 트래픽 통합 기록', [
      rangeSel(st.hours, v => { st.hours = v; save(); refresh().catch(e => toast(e.message, true)); }),
      h('button', { class: 'btn', onclick: () => refresh().catch(e => toast(e.message, true)) }, '새로 고침')]),
    kpis,
    card('작업 목록', body, h('span', { class: 'note' }, '원천: console.a2a_task (브리지가 직접 적재)'), true),
    card('에이전트별', byAgent, h('span', { class: 'note' }, '경로 = gateway(LiteLLM 과금) / subscription(구독 로그인)'), true));
  await refresh();
};

// ------------------------------------------------------------ 시작
const ME_READY = api('me', { keep: true }).then(m => {
  ME = m || { admin: false };
  if (ME.tz) TZ = ME.tz;
  put($('#me'), ME.actor ? h('span', {}, ME.actor, ' ', ME.admin ? h('span', { class: 'tag blue' }, '관리자') : h('span', { class: 'tag' }, '조회 전용')) : h('span', { class: 'tag' }, '조회 전용'));
}).catch(() => {
  put($('#me'), h('span', { class: 'tag' }, '조회 전용'));
});
(async () => {
  const { parts } = hashState();
  const id = parts[0] || 'home';
  // 홈은 관리자 여부를 쓰지 않으므로 api/me 응답을 기다리지 않고 바로 조회 시작
  if (id !== 'home') await ME_READY;
  if (!location.hash) location.hash = '#/home'; else route();
})();
