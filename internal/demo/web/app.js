const $ = (id) => document.getElementById(id);
const make = (tag, props = {}, ...children) => {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
};
// Changing only what differs keeps focus, scrolling and screen readers calm.
const set = (node, key, value) => { if (node[key] !== value) node[key] = value; };
const attribute = (node, key, value) => { if (node.getAttribute(key) !== String(value)) node.setAttribute(key, value); };
const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;

let room = sessionStorage.getItem('baant-room');
let chosen = null;
let last = null;
let turn = 0; // answers to older questions are ignored
let timer;

async function ask(path, method = 'GET', body = undefined) {
  const response = await fetch(path, { method, body: body && JSON.stringify(body), signal: AbortSignal.timeout(20_000) });
  const reply = await response.json().catch(() => ({}));
  if (!response.ok) throw Object.assign(new Error(reply.error ?? 'The server did not answer properly.'), { status: response.status });
  return reply;
}

function trouble(text) {
  set($('problem'), 'textContent', text);
  $('problem').hidden = !text;
}

async function update(path, method, body) {
  clearTimeout(timer);
  const mine = ++turn;
  try {
    const state = await ask(path, method, body);
    if (mine !== turn) return;
    trouble('');
    draw(state);
  } catch (error) {
    if (mine !== turn) return;
    if (error.status === 404) {
      room = null;
      await open('Your last group had ended, so this is a new one.');
      return;
    }
    trouble(error.status ? error.message : 'The connection is lost. Trying again.');
  }
  timer = setTimeout(() => update(`api/rooms/${room}`), document.hidden ? 5000 : 500);
}

async function open(note = '') {
  clearTimeout(timer);
  const mine = ++turn;
  chosen = null;
  $('loading').hidden = false;
  try {
    const state = await ask('api/rooms', 'POST');
    if (mine !== turn) return;
    room = state.room;
    sessionStorage.setItem('baant-room', room);
    trouble(note);
    draw(state);
    timer = setTimeout(() => update(`api/rooms/${room}`), note ? 4000 : 500);
  } catch (error) {
    if (mine !== turn) return;
    trouble(error.status ? error.message : 'The server cannot be reached. Trying again.');
    timer = setTimeout(() => open(), 10_000);
  } finally {
    if (mine === turn) $('loading').hidden = true;
  }
}

function build(state) {
  $('files').replaceChildren(...state.files.map((file, i) => make('button', { type: 'button', onclick: () => { chosen = i; update(`api/rooms/${room}/files/${i}`, 'POST'); } }, file.name, make('span'))));
  $('legend').replaceChildren(
    ...state.students.map((s, i) => make('li', {}, make('i', { className: `p${i}` }), i ? `from ${s.name}` : 'from you')),
    make('li', {}, make('i', { className: 'ph' }), 'had it already'),
  );
  $('students').replaceChildren(...state.students.map((s, i) => {
    const change = (next) => update(`api/rooms/${room}/students/${i}`, 'PUT', { online: last.students[i].online, faulty: last.students[i].faulty, ...next });
    const off = make('button', { type: 'button', onclick: () => change({ online: !last.students[i].online }) }, 'Offline');
    const bad = make('button', { type: 'button', onclick: () => change({ faulty: !last.students[i].faulty }) }, 'Sends damaged pieces');
    off.setAttribute('aria-label', i ? `${s.name} is offline` : 'You are offline');
    bad.setAttribute('aria-label', `${s.name} sends damaged pieces`);
    const pieces = make('div', { className: 'pieces' });
    pieces.setAttribute('role', 'img');
    return make('li', {}, make('div', { className: 'who' }, make('strong', { textContent: s.name }), make('span')), pieces, make('div', { className: 'switches' }, off, ...(i ? [bad] : [])));
  }));
}

function headline(state) {
  if (chosen === null) return 'Pick a file above.';
  const file = state.files[chosen];
  const { have, done } = state.students[0].files[chosen];
  const got = have.replaceAll('.', '').length;
  const from = new Set(have.replaceAll(/[.h]/g, '')).size;
  if (done) return `You have all of ${file.name}. Its ${file.pieces} pieces came from ${plural(from, 'student')}.`;
  if (!state.students[0].online) return 'You are offline. What you have is kept.';
  const reachable = [...have].every((c, p) => c !== '.' || state.students.some((s, i) => i && s.online && !s.faulty && s.files[chosen].have[p] !== '.'));
  return reachable ? `Fetching ${file.name}` : `Waiting: nobody can give you the ${file.pieces - got === 1 ? 'missing piece' : 'missing pieces'} right now.`;
}

function draw(state) {
  const fresh = last?.room !== state.room;
  last = state;
  if (fresh) {
    build(state);
    const going = state.files.findLastIndex((f) => f.started);
    chosen = going < 0 ? null : going;
  }
  $('stage').hidden = false;
  $('loading').hidden = true;
  state.files.forEach((file, i) => {
    const button = $('files').children[i];
    attribute(button, 'aria-pressed', i === chosen);
    set(button.lastChild, 'textContent', `${file.about}. ${Math.round(file.size / 1024)} KB, ${file.pieces} pieces${file.started ? '. Fetched here' : ''}`);
  });
  set($('result'), 'textContent', headline(state));
  const mine = chosen !== null && state.students[0].files[chosen].done;
  $('save').hidden = !mine;
  if (mine) attribute($('save'), 'href', `api/rooms/${room}/files/${chosen}`);
  state.students.forEach((s, i) => {
    const row = $('students').children[i];
    const [who, pieces, switches] = row.children;
    row.classList.toggle('offline', !s.online);
    const have = chosen === null ? '' : s.files[chosen].have;
    const got = have.replaceAll('.', '').length;
    const parts = chosen === null ? [] : [`${got} of ${have.length}`];
    parts.push(`sent ${s.sent}`);
    if (!s.online) parts.unshift('offline');
    set(who.lastChild, 'textContent', parts.join(', '));
    attribute(pieces, 'aria-label', chosen === null ? 'No file chosen' : `${got} of ${have.length} pieces`);
    while (pieces.children.length > have.length) pieces.lastChild.remove();
    while (pieces.children.length < have.length) pieces.append(make('i'));
    [...have].forEach((c, p) => set(pieces.children[p], 'className', c === '.' ? '' : `p${c}`));
    attribute(switches.children[0], 'aria-pressed', !s.online);
    if (switches.children[1]) attribute(switches.children[1], 'aria-pressed', s.faulty);
  });
  const log = $('log');
  const drawn = fresh ? 0 : Number(log.dataset.logged ?? 0);
  if (fresh) log.replaceChildren();
  state.log.slice(Math.max(0, state.log.length - (state.logged - drawn))).forEach((line) => log.prepend(make('li', { textContent: line })));
  while (log.children.length > 40) log.lastChild.remove();
  log.dataset.logged = state.logged;
}

$('again').onclick = () => open();
document.addEventListener('visibilitychange', () => { if (!document.hidden && room) update(`api/rooms/${room}`); });
if (room) update(`api/rooms/${room}`);
else open();
