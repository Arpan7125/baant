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
let note = ''; // stays until the visitor does something
let ended = false;
let hiddenSince = document.hidden ? Date.now() : 0;

async function ask(path, method = 'GET', body = undefined) {
  const slow = setTimeout(() => { $('slow').hidden = false; }, 3000);
  try {
    const response = await fetch(path, { method, body: body && JSON.stringify(body), signal: AbortSignal.timeout(20_000) });
    const reply = await response.json().catch(() => null);
    if (!response.ok || !reply) throw Object.assign(new Error(reply?.error ?? 'The server did not answer properly.'), { status: response.status });
    return reply;
  } finally {
    clearTimeout(slow);
    $('slow').hidden = true;
  }
}

function trouble(text) {
  const all = [note, text].filter(Boolean).join(' ');
  set($('problem'), 'textContent', all);
  $('problem').hidden = !all;
  hint();
}

function later() {
  clearTimeout(timer);
  // A forgotten tab lets its group end, so that others get the place.
  if (ended || (document.hidden && Date.now() - hiddenSince > 5 * 60_000)) return;
  timer = setTimeout(() => (room ? update() : open()), !room ? 10_000 : document.hidden ? 5000 : 500);
}

/** Gets the current state, or changes something and gets the state after that. */
async function update(path = '', method = 'GET', body = undefined, undo = undefined) {
  clearTimeout(timer);
  const mine = ++turn;
  const change = method !== 'GET';
  if (change) note = '';
  try {
    const state = await ask(`api/rooms/${room}${path}`, method, body);
    if (mine !== turn) return;
    trouble('');
    draw(state);
  } catch (error) {
    if (change && error.status !== 404) note = 'Your last click did not go through. Please try again.';
    if (mine !== turn) return;
    if (error.status === 404) {
      if (!last) { // the group from before a reload
        room = null;
        note = 'Your last group had ended, so this is a new one.';
        return open();
      }
      ended = true;
      note = 'This group has ended. Press "Start over" for a new one.';
      undo?.();
      trouble('');
      draw(last);
      return;
    }
    trouble(error.status ? '' : 'The connection is lost. Trying again.');
  }
  later();
}

/** Makes a new group. The old one stays until the new one is there. */
async function open() {
  clearTimeout(timer);
  const mine = ++turn;
  const old = room;
  $('again').disabled = true;
  $('loading').hidden = Boolean(last);
  try {
    const state = await ask(`api/rooms${old ? `?instead=${encodeURIComponent(old)}` : ''}`, 'POST');
    if (mine !== turn) return;
    room = state.room;
    ended = false;
    sessionStorage.setItem('baant-room', room);
    sessionStorage.removeItem('baant-file');
    trouble('');
    draw(state);
  } catch (error) {
    if (mine !== turn) return;
    if (old) note = `${error.status ? error.message : 'The server cannot be reached.'} ${ended ? 'Try again in a minute.' : 'Your group stays as it is.'}`;
    trouble(old ? '' : `${error.status ? error.message : 'The server cannot be reached.'} Trying again by itself.`);
  } finally {
    $('again').disabled = false;
    if (mine === turn) $('loading').hidden = true;
  }
  later();
}

function choose(i) {
  if (!last || ended) return;
  chosen = i;
  sessionStorage.setItem('baant-file', i);
  const click = update(`/files/${i}`, 'POST');
  trouble('');
  draw(last);
  if (table && $('table').getBoundingClientRect().top > innerHeight * 0.4) { // below the buttons on a phone
    $('result').scrollIntoView({ behavior: calm.matches ? 'auto' : 'smooth' });
  }
  return click;
}

function change(i, what) {
  if (!last || ended) return;
  const value = !last.students[i][what];
  const student = last.students[i];
  const click = update(`/students/${i}`, 'PUT', { [what]: value }, () => { student[what] = !value; });
  student[what] = value; // shown at once, and the next click builds on it
  trouble('');
  draw(last);
  return click;
}

const calm = matchMedia('(prefers-reduced-motion: reduce)');
let table = null;

/** The line under the table. On a phone, the messages at the top may be out of sight. */
function hint() {
  const plates = `${matchMedia('(hover: none)').matches ? 'Tap' : 'Click'} a plate to take that student offline`;
  const message = $('problem').hidden ? '' : $('problem').textContent;
  const ready = $('table').dataset.ready !== undefined;
  set($('hint'), 'textContent', ready ? (ended ? 'This group has ended.' : message || plates) : message ? '' : 'Setting the table…');
  $('fresh').hidden = !ended;
}

/** Puts the newest state on the table, as soon as there is a table and a state. */
function serve() {
  if (!table || !last) return;
  table.show(last, chosen ?? 0);
  $('table').dataset.ready = '';
  hint();
}

/** The 3D table shows the same as the list. The page works without it. */
async function setTable() {
  const box = $('table');
  const none = () => { table = null; delete box.dataset.ready; box.dataset.none = ''; };
  if (!window.WebGL2RenderingContext || navigator.connection?.saveData) return none();
  try {
    const { createTable } = await import('./table.js');
    let gone;
    table = await createTable($('view'), {
      words: ['OS', 'F=ma', 'Q&A'], // in the order of the files
      still: calm.matches,
      active: () => Boolean(last) && !ended,
      onPlate: (i) => change(i, 'online'),
      onLost: (lost) => { // the graphics card may come back
        clearTimeout(gone);
        if (lost) gone = setTimeout(() => { box.dataset.none = ''; }, 5000);
        else delete box.dataset.none;
      },
    });
    serve();
  } catch (error) {
    console.warn('The 3D table could not start.', error);
    none();
  }
}

/** A line of the log about a damaged piece, shown on the table. */
function spoil(state, line) {
  const [, to, piece, file, from] = line.match(/^(\w+) got a damaged piece (\d+) of (.+) from (\w+) and /) ?? [];
  if (file !== state.files[chosen]?.name) return;
  const at = (name) => state.students.findIndex((s) => s.name.toLowerCase() === name.toLowerCase());
  if (at(to) >= 0 && at(from) >= 0) table?.spoil(at(to), at(from), piece - 1);
}

const initial = (state, c) => (/\d/.test(c) ? state.students[c].name[0] : '');

function build(state) {
  $('files').replaceChildren(...state.files.map((file, i) => make('button', { type: 'button', onclick: () => choose(i) }, file.name, make('span'))));
  $('legend').replaceChildren(
    ...state.students.map((s, i) => make('li', {}, make('i', { className: `p${i}`, ariaHidden: 'true' }, s.name[0]), i ? `from ${s.name}` : 'from you')),
    make('li', {}, make('i', { className: 'ph' }), 'had it already'),
  );
  $('students').replaceChildren(...state.students.map((s, i) => {
    const pieces = make('div', { className: 'pieces' });
    pieces.setAttribute('role', 'img');
    const off = make('button', { type: 'button', onclick: () => change(i, 'online') });
    const bad = make('button', { type: 'button', onclick: () => change(i, 'faulty') });
    return make('li', {}, make('div', { className: 'who' }, make('strong', { textContent: s.name }), make('span')), pieces, make('div', { className: 'switches' }, off, ...(i ? [bad] : [])));
  }));
}

function headline(state) {
  if (ended) return 'This group has ended.';
  if (chosen === null) return '';
  const file = state.files[chosen];
  const { have, done } = state.students[0].files[chosen];
  const from = new Set(have.replaceAll(/[.h]/g, '')).size;
  if (done) return `You have it all: ${file.pieces} pieces from ${plural(from, 'student')}.`;
  if (!file.started) return `${file.name} is not being fetched yet.`;
  if (!state.students[0].online) return 'You are offline. What you have is kept.';
  const missing = [...have].flatMap((c, p) => (c === '.' ? [p] : []));
  const stuck = missing.filter((p) => !state.students.some((s, i) => i && s.online && !s.faulty && s.files[chosen].have[p] !== '.'));
  if (stuck.length && stuck.length === missing.length) return 'Waiting: nobody can give you the missing pieces right now.';
  return stuck.length ? `Fetching ${file.name}. Nobody can give you some of its pieces right now.` : `Fetching ${file.name}`;
}

function label(button, name, on, start, stop) {
  set(button, 'textContent', on ? stop : start);
  attribute(button, 'aria-label', `${on ? stop : start}: ${name}`);
  button.classList.toggle('on', on);
}

const origin = (state, have) => [...state.students.entries()]
  .map(([i, s]) => [have.split(String(i)).length - 1, i ? s.name : 'you'])
  .concat([[have.split('h').length - 1, 'the start']])
  .filter(([n]) => n)
  .map(([n, who]) => `${n} from ${who}`);

function draw(state) {
  const fresh = last?.room !== state.room;
  last = state;
  if (fresh) {
    build(state);
    const seen = Number(sessionStorage.getItem('baant-file') ?? -1);
    const going = state.files[seen]?.started ? seen : state.files.findLastIndex((f) => f.started);
    chosen = going < 0 ? null : going;
  }
  $('stage').hidden = false;
  $('pick').hidden = false;
  $('loading').hidden = true;
  state.files.forEach((file, i) => {
    const button = $('files').children[i];
    attribute(button, 'aria-pressed', i === chosen);
    set(button.lastChild, 'textContent', `${file.about}. ${Math.round(file.size / 1024)} KB, ${file.pieces} pieces${state.students[0].files[i].done ? '. You have it' : file.started ? '. On its way' : ''}`);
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
    parts.push(`sent ${s.sent} in all`);
    if (s.faulty) parts.unshift('sends damaged pieces');
    if (!s.online) parts.unshift('offline');
    set(who.lastChild, 'textContent', parts.join(', '));
    attribute(pieces, 'aria-label', chosen === null ? 'No file chosen' : [`${got} of ${have.length} pieces`, ...origin(state, have)].join(', '));
    while (pieces.children.length > have.length) pieces.lastChild.remove();
    while (pieces.children.length < have.length) pieces.append(make('i'));
    [...have].forEach((c, p) => {
      set(pieces.children[p], 'className', c === '.' ? '' : `p${c}`);
      set(pieces.children[p], 'textContent', initial(state, c));
    });
    label(switches.children[0], s.name, !s.online, i ? 'Take offline' : 'Go offline', i ? 'Bring back' : 'Come back');
    if (i) label(switches.children[1], s.name, s.faulty, 'Damage pieces', 'Send good pieces');
  });
  const log = $('log');
  const drawn = fresh ? 0 : Number(log.dataset.logged ?? 0);
  if (fresh) log.replaceChildren();
  state.log.slice(Math.max(0, state.log.length - (state.logged - drawn))).forEach((line) => {
    log.prepend(make('li', { textContent: line }));
    if (!fresh) spoil(state, line);
  });
  while (log.children.length > 40) log.lastChild.remove();
  log.dataset.logged = state.logged;
  for (const button of document.querySelectorAll('#files button, #students button')) set(button, 'disabled', ended);
  serve();
}

for (const id of ['again', 'fresh']) $(id).onclick = () => { note = ''; open(); };
document.addEventListener('visibilitychange', () => {
  hiddenSince = Date.now();
  if (!document.hidden && room && !ended) update();
});
hint();
setTable();
if (room) update();
else open();
