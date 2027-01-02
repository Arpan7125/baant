// The table in the hero: six steel plates, and a file as a slab of sweet that is cut and passed round.
// It only shows what the demo server reports. The list below it says the same in words.
import {
  AmbientLight, BoxGeometry, CanvasTexture, CircleGeometry, Color, DirectionalLight, Group, InstancedBufferAttribute, InstancedMesh,
  LatheGeometry, Matrix4, Mesh, MeshStandardMaterial, PCFShadowMap, PerspectiveCamera, PlaneGeometry, PMREMGenerator, Quaternion,
  Raycaster, Scene, ShadowMaterial, SphereGeometry, SRGBColorSpace, Vector2, Vector3, WebGLRenderer,
} from 'three';
import { RoomEnvironment } from 'three/addons/environments/RoomEnvironment.js';
import { RoundedBoxGeometry } from 'three/addons/geometries/RoundedBoxGeometry.js';

// The same colours as in style.css. "h" is a piece that was there from the start.
const COLOURS = { 0: '#4a2a1a', 1: '#c93a60', 2: '#f0a21c', 3: '#2f7448', 4: '#70409c', 5: '#1f6f8b', h: '#fff1d6' };
const PLATE = 1.5;
const MOST = 40; // pieces on a plate
const WIDE = [[0, 3.4], [-3.2, 1.8], [-3.2, -1.8], [0, -3.4], [3.2, -1.8], [3.2, 1.8]];
const TALL = [[-1.65, 3.7], [1.65, 3.7], [-1.65, 0], [1.65, 0], [-1.65, -3.7], [1.65, -3.7]];
const FLIGHT = 750;
const smooth = (t) => t * t * (3 - 2 * t);
const clamp = (t) => Math.min(1, Math.max(0, t));
const gridOf = (pieces) => (pieces > 32 ? [8, 5] : pieces > 24 ? [8, 4] : [6, 4]);

function steel(points, material) {
  const mesh = new Mesh(new LatheGeometry(points.map(([x, y]) => new Vector2(x, y)), 72), material);
  mesh.castShadow = true;
  mesh.receiveShadow = true;
  return mesh;
}

/** What is written across the whole slab, so that a full plate can be read. */
function writing(text, [columns, rows]) {
  const canvas = document.createElement('canvas');
  canvas.width = columns * 64;
  canvas.height = rows * 64;
  const pen = canvas.getContext('2d');
  pen.fillRect(0, 0, canvas.width, canvas.height);
  pen.fillStyle = '#fff';
  pen.textAlign = 'center';
  pen.textBaseline = 'alphabetic';
  let size = canvas.height;
  do pen.font = `700 ${size -= 4}px "Baloo 2", sans-serif`; while (pen.measureText(text).width > canvas.width * 0.86);
  const { actualBoundingBoxAscent: up, actualBoundingBoxDescent: down } = pen.measureText(text);
  pen.fillText(text, canvas.width / 2, (canvas.height + up - down) / 2);
  const map = new CanvasTexture(canvas);
  map.anisotropy = 8;
  return map;
}

export async function createTable(holder, { words, still = false, active = () => true, onPlate, onLost }) {
  await Promise.all([document.fonts.load('700 100px "Baloo 2"'), document.fonts.load('600 40px "Baloo 2"')]).catch(() => {});
  const renderer = new WebGLRenderer({ alpha: true, antialias: true, powerPreference: 'low-power' });
  renderer.shadowMap.enabled = true;
  renderer.shadowMap.type = PCFShadowMap;
  const canvas = renderer.domElement;
  const scene = new Scene();
  const metal = new MeshStandardMaterial({ color: '#eef0ec', metalness: 0.92, roughness: 0.24, side: 2, envMapIntensity: 0.75 });
  const shiny = [metal];
  let surroundings;
  /** What the steel reflects. The graphics card draws it, so it has to be drawn again after the card was lost. */
  const reflect = () => {
    surroundings?.dispose();
    const light = new PMREMGenerator(renderer);
    const room = new RoomEnvironment();
    surroundings = light.fromScene(room, 0.03);
    scene.environment = surroundings.texture;
    shiny.forEach((one) => { one.envMap = surroundings.texture; });
    room.dispose();
    light.dispose();
  };
  scene.environmentIntensity = 0.5;
  reflect();
  scene.add(new AmbientLight('#fff6dd', 0.35));
  const sun = new DirectionalLight('#fff4dc', 1.75);
  sun.position.set(-5, 11, -3);
  sun.castShadow = true;
  sun.shadow.mapSize.set(2048, 2048);
  sun.shadow.radius = 5;
  sun.shadow.bias = -0.0004;
  sun.shadow.normalBias = 0.05;
  Object.assign(sun.shadow.camera, { left: -8, right: 8, top: 8, bottom: -8, near: 1, far: 26 });
  scene.add(sun);
  const table = new Mesh(new PlaneGeometry(60, 60), new ShadowMaterial({ color: '#33420d', opacity: 0.34 }));
  table.rotation.x = -Math.PI / 2;
  table.receiveShadow = true;
  scene.add(table);

  // Plates, and the lids that go on when somebody is offline.
  const plates = WIDE.map((_, i) => {
    const plate = new Group();
    plate.add(steel([[0, 0.05], [1.2, 0.05], [1.3, 0.07], [1.38, 0.2], [1.44, 0.235], [PLATE, 0.235], [PLATE, 0.21], [1.45, 0.2], [1.36, 0], [0, 0]], metal));
    const lid = new Group();
    const cover = metal.clone();
    cover.transparent = true;
    shiny.push(cover);
    const arch = Array.from({ length: 15 }, (_, k) => [Math.sin(((14 - k) / 14) * (Math.PI / 2)) * 1.36, 0.24 + Math.cos(((14 - k) / 14) * (Math.PI / 2)) * 0.62]);
    lid.add(steel([[1.44, 0.24], ...arch], cover));
    const knob = new Mesh(new SphereGeometry(0.15, 24, 16), cover);
    knob.position.y = 0.96;
    knob.castShadow = true;
    lid.add(knob);
    lid.visible = false;
    plate.add(lid);
    const touch = new Mesh(new CircleGeometry(PLATE, 24), new ShadowMaterial({ opacity: 0 }));
    touch.rotation.x = -Math.PI / 2;
    touch.position.y = 0.3;
    touch.userData.student = i;
    plate.add(touch);
    scene.add(plate);
    return { plate, lid, cover, touch, closed: 0, goal: 0 };
  });

  // Every piece of every plate is one instance of the same rounded block.
  const block = new RoundedBoxGeometry(1, 1, 1, 3, 0.09);
  const cells = new InstancedBufferAttribute(new Float32Array(6 * MOST * 2), 2);
  block.setAttribute('cell', cells);
  const own = { word: { value: null }, grid: { value: new Vector2(8, 5) } };
  const sweet = new MeshStandardMaterial({ roughness: 0.62, envMapIntensity: 0.7 });
  sweet.onBeforeCompile = (shader) => {
    Object.assign(shader.uniforms, own);
    shader.vertexShader = `attribute vec2 cell; uniform vec2 grid; varying vec3 vWord;\n${shader.vertexShader}`
      .replace('#include <begin_vertex>', `#include <begin_vertex>
        vWord = vec3((cell.x + position.x + 0.5) / grid.x, 1.0 - (cell.y + position.z + 0.5) / grid.y, step(0.5, normal.y));`);
    shader.fragmentShader = `uniform sampler2D word; varying vec3 vWord;\n${shader.fragmentShader}`
      .replace('#include <color_fragment>', `#include <color_fragment>
        float pale = step(0.3, dot(diffuseColor.rgb, vec3(0.2126, 0.7152, 0.0722)));
        diffuseColor.rgb = mix(diffuseColor.rgb, mix(vec3(1.0, 0.9, 0.72), vec3(0.16, 0.045, 0.015), pale), texture2D(word, vWord.xy).r * vWord.z);`);
  };
  const pieces = new InstancedMesh(block, sweet, 6 * MOST);
  pieces.castShadow = true;
  pieces.receiveShadow = true;
  pieces.frustumCulled = false;
  scene.add(pieces);
  const tints = Object.fromEntries(Object.entries(COLOURS).map(([who, colour]) => [who, new Color(colour)]));
  const paint = { white: new Color('#fff') };
  for (let i = 0; i < 6 * MOST; i++) pieces.setColorAt(i, paint.white);

  // Damaged pieces: thrown off the table as soon as they arrive.
  const thrown = [];
  const burnt = new Color('#2b2724');
  const plain = new RoundedBoxGeometry(1, 1, 1, 2, 0.09);

  // The tracker is a slip of paper in the middle: who has something of which file, and no file.
  const slip = document.createElement('canvas');
  slip.width = 512;
  slip.height = 512;
  const slipMap = new CanvasTexture(slip);
  slipMap.colorSpace = SRGBColorSpace;
  slipMap.anisotropy = 8;
  const paper = new Mesh(new BoxGeometry(2.1, 0.04, 2.1), new MeshStandardMaterial({ map: slipMap, roughness: 0.95 }));
  paper.position.y = 0.03;
  paper.rotation.y = 0.07;
  paper.castShadow = true;
  paper.receiveShadow = true;
  scene.add(paper);
  let listed = '';
  const list = (state) => {
    const holders = state.files.map((_, f) => state.students.flatMap((s, i) => (s.online && /[^.]/.test(s.files[f].have) ? [i] : [])));
    if (listed === JSON.stringify(holders)) return;
    listed = JSON.stringify(holders);
    const pen = slip.getContext('2d');
    pen.fillStyle = '#fffaf0';
    pen.fillRect(0, 0, 512, 512);
    pen.fillStyle = '#2b1810';
    pen.textAlign = 'left';
    pen.font = '600 62px "Baloo 2", sans-serif';
    pen.fillText('Who has what', 40, 92);
    holders.forEach((who, f) => {
      const y = 190 + f * 118;
      pen.fillStyle = '#2b1810';
      pen.textAlign = 'left';
      pen.font = '600 44px "Baloo 2", sans-serif';
      pen.fillText(words[f], 40, y + 15);
      pen.fillRect(40, y + 52, 432, 3);
      who.forEach((i, k) => {
        pen.fillStyle = COLOURS[i];
        pen.beginPath();
        pen.arc(214 + k * 50, y, 22, 0, 7);
        pen.fill();
        pen.fillStyle = i === 2 ? '#2b1810' : '#fff';
        pen.textAlign = 'center';
        pen.font = '600 30px "Baloo 2", sans-serif';
        pen.fillText(state.students[i].name[0], 214 + k * 50, y + 10);
      });
    });
    slipMap.needsUpdate = true;
  };

  const tags = WIDE.map(() => {
    const tag = document.createElement('span');
    tag.className = 'tag';
    tag.append(document.createElement('strong'), ' ', document.createElement('span'));
    return tag;
  });
  holder.append(canvas, ...tags);

  let now = performance.now();
  let places = WIDE;
  let shown = null; // room and file on the table
  let latest = ''; // what was shown last, to draw only when something is different
  let grid = [8, 5];
  let cell = 0.27;
  let cut = 0; // 0 is one slab, 1 is separate pieces
  let cutGoal = 0;
  const held = Array.from({ length: 6 }, () => Array.from({ length: MOST }, () => ({ who: '.', from: -1, start: 0, length: 0 })));
  const maps = new Map();

  const spot = (student, p, out) => out.set(
    places[student][0] + (p % grid[0] - (grid[0] - 1) / 2) * cell, 0.15, places[student][1] + (Math.floor(p / grid[0]) - (grid[1] - 1) / 2) * cell);
  const a = new Vector3();
  const b = new Vector3();
  const size = new Vector3();
  const turn = new Quaternion();
  const none = new Quaternion();
  const axis = new Vector3(0.3, 0, 1).normalize();
  const matrix = new Matrix4();

  /** Puts everything where it belongs at this moment. Returns whether something still moves. */
  const place = (passed) => {
    let busy = false;
    if (cut !== cutGoal) { cut = clamp(cut + Math.sign(cutGoal - cut) * passed / 500); busy = true; }
    plates.forEach((one) => {
      if (one.closed !== one.goal) { one.closed = clamp(one.closed + Math.sign(one.goal - one.closed) * passed / 420); busy = true; }
      const down = smooth(one.closed);
      one.lid.visible = one.closed > 0;
      one.lid.position.y = (1 - down) * 2.2;
      one.cover.opacity = clamp(down * 1.6);
    });
    const width = cell * (1 - 0.13 * smooth(cut));
    held.forEach((row, student) => row.forEach((piece, p) => {
      const at = student * MOST + p;
      const t = piece.who === '.' ? 0 : piece.length ? clamp((now - piece.start) / piece.length) : 1;
      if (piece.who === '.' || (t === 0 && piece.length)) {
        pieces.setMatrixAt(at, matrix.makeScale(0, 0, 0));
        busy ||= piece.who !== '.';
        return;
      }
      spot(student, p, b);
      turn.copy(none);
      let grown = 1;
      if (t < 1) {
        busy = true;
        if (piece.from >= 0) {
          spot(piece.from, p, a);
          const far = smooth(t);
          b.lerpVectors(a, b, far);
          b.y += Math.sin(Math.PI * far) * 1.25;
          turn.setFromAxisAngle(axis, Math.sin(Math.PI * far) * 0.7);
        } else grown = smooth(t);
      }
      size.set(width * grown, 0.2 * grown, width * grown);
      pieces.setMatrixAt(at, matrix.compose(b, turn, size));
    }));
    pieces.instanceMatrix.needsUpdate = true;
    for (let i = thrown.length - 1; i >= 0; i--) {
      const { mesh, from, to, p, start } = thrown[i];
      const t = (now - start) / FLIGHT;
      busy = true;
      mesh.visible = t > 0;
      if (t < 1) {
        spot(from, p, a);
        spot(to, p, b);
        mesh.position.lerpVectors(a, b, smooth(clamp(t)));
        mesh.position.y += Math.sin(Math.PI * smooth(clamp(t))) * 1.25;
      } else {
        const out = t - 1;
        mesh.material.color.copy(burnt);
        spot(to, p, mesh.position);
        const away = Math.hypot(...places[to]) || 1;
        mesh.position.x += (places[to][0] / away) * out * 2.4;
        mesh.position.z += (places[to][1] / away) * out * 2.4;
        mesh.position.y += 0.2 + 3.4 * out - 3.6 * out * out;
        mesh.rotation.set(out * 7, 0, out * 5);
      }
      mesh.scale.set(width, 0.2, width).multiplyScalar(clamp((2 - t) * 4));
      if (t >= 2) {
        scene.remove(mesh);
        mesh.material.dispose();
        thrown.splice(i, 1);
      }
    }
    return busy;
  };

  const camera = new PerspectiveCamera(26, 1, 1, 100);
  const aim = new Vector3();
  const seat = new Vector3(0, 1.75, 1).normalize();
  /** Moves the camera so that all plates just fit. */
  const fit = () => {
    const { clientWidth: w, clientHeight: h } = holder;
    if (!w || !h) return false;
    const tall = w / h < 0.9;
    places = tall ? TALL : WIDE;
    paper.visible = !tall;
    plates.forEach(({ plate }, i) => plate.position.set(places[i][0], 0, places[i][1]));
    renderer.setPixelRatio(Math.min(devicePixelRatio, 2));
    renderer.setSize(w, h);
    camera.aspect = w / h;
    camera.updateProjectionMatrix();
    aim.set(0, 0, 0);
    let far = 24;
    for (let i = 0; i < 24; i++) {
      camera.position.copy(seat).multiplyScalar(far).add(aim);
      camera.lookAt(aim);
      camera.updateMatrixWorld();
      let [left, right, low, high] = [1e9, -1e9, 1e9, -1e9];
      for (const [x, z] of places) {
        for (let k = 0; k < 12; k++) {
          a.set(x + Math.cos(k * Math.PI / 6) * PLATE, 0.2, z + Math.sin(k * Math.PI / 6) * PLATE).project(camera);
          left = Math.min(left, a.x); right = Math.max(right, a.x); low = Math.min(low, a.y - 34 / h); high = Math.max(high, a.y);
        }
      }
      aim.z -= ((low + high) / 2) * far * 0.25;
      far *= 1 + (Math.max((right - left) / 2 / (1 - 12 / w), (high - low) / 2 / 0.95) - 1) * 0.8;
    }
    places.forEach(([x, z], i) => {
      a.set(x, 0.1, z + PLATE).project(camera);
      tags[i].style.transform = `translate(-50%, -6px) translate(${((a.x + 1) / 2 * w).toFixed(1)}px, ${((1 - a.y) / 2 * h).toFixed(1)}px)`;
    });
    return true;
  };

  let frame = 0;
  let seen = true;
  let lost = false;
  let before = 0;
  const draw = (time) => {
    frame = 0;
    if (lost) return;
    const passed = before ? Math.min(60, time - before) : 16;
    now += passed;
    before = time;
    const busy = place(passed);
    renderer.render(scene, camera);
    if (busy && seen && !document.hidden) frame = requestAnimationFrame(draw);
    else before = 0;
  };
  const wake = () => { if (!frame && !lost && seen) frame = requestAnimationFrame(draw); };
  const resize = new ResizeObserver(() => { if (fit()) { place(0); if (!lost) renderer.render(scene, camera); wake(); } });
  resize.observe(holder);
  const watch = new IntersectionObserver(([entry]) => { seen = entry.isIntersecting; if (seen) wake(); });
  watch.observe(holder);
  const visible = () => { if (!document.hidden) wake(); };
  document.addEventListener('visibilitychange', visible);

  const ray = new Raycaster();
  const point = new Vector2();
  const under = (event) => {
    if (!active()) return undefined;
    const box = canvas.getBoundingClientRect();
    point.set((event.clientX - box.left) / box.width * 2 - 1, 1 - (event.clientY - box.top) / box.height * 2);
    ray.setFromCamera(point, camera);
    return ray.intersectObjects(plates.map((one) => one.touch))[0]?.object.userData.student;
  };
  canvas.addEventListener('click', (event) => { const i = under(event); if (i !== undefined) onPlate?.(i); });
  canvas.addEventListener('pointermove', (event) => { canvas.style.cursor = under(event) === undefined ? '' : 'pointer'; });
  canvas.addEventListener('webglcontextlost', (event) => { event.preventDefault(); lost = true; cancelAnimationFrame(frame); frame = 0; onLost?.(true); });
  canvas.addEventListener('webglcontextrestored', () => { lost = false; reflect(); onLost?.(false); fit(); wake(); });

  return {
    /** Shows one file of the group. New pieces fly in from whoever sent them. */
    show(state, file) {
      const news = JSON.stringify([state.room, file, state.files[file].started, state.students.map((s) => [s.online, s.faulty, s.files.map((f) => f.have)])]);
      if (news === latest) return;
      latest = news;
      const all = state.files[file].pieces;
      const fresh = shown !== `${state.room} ${file}`;
      // Nobody watches: put things down without a flight, so that nothing has to catch up later.
      const quick = still || !seen || document.hidden;
      if (fresh) {
        shown = `${state.room} ${file}`;
        grid = gridOf(all);
        cell = grid[0] === 8 ? 0.28 : 0.33;
        if (!maps.has(file)) maps.set(file, writing(words[file], grid));
        own.word.value = maps.get(file);
        own.grid.value.set(...grid);
        for (let i = 0; i < 6 * MOST; i++) cells.setXY(i, (i % MOST) % grid[0], Math.floor((i % MOST) / grid[0]));
        cells.needsUpdate = true;
        cut = state.files[file].started ? 1 : 0;
      }
      cutGoal = state.files[file].started ? 1 : 0;
      if (quick) cut = cutGoal;
      state.students.forEach((student, i) => {
        const have = student.files[file].have;
        held[i].forEach((piece, p) => {
          const who = have[p] ?? '.';
          if (!fresh && piece.who === who) return;
          const sent = /\d/.test(who);
          piece.who = who;
          piece.from = sent && !fresh ? Number(who) : -1;
          piece.length = quick || who === '.' ? 0 : fresh ? 260 : FLIGHT;
          piece.start = now + (fresh ? p * 6 : Math.random() * 420);
          if (who !== '.') pieces.setColorAt(i * MOST + p, tints[who]);
        });
        plates[i].goal = student.online ? 0 : 1;
        if (fresh || quick) plates[i].closed = plates[i].goal;
        const [name, about] = tags[i].children;
        name.textContent = student.name;
        about.textContent = !student.online ? 'offline' : student.faulty ? 'damaged' : `${have.replaceAll('.', '').length} of ${have.length}`;
        tags[i].classList.toggle('warn', student.faulty || !student.online);
      });
      pieces.instanceColor.needsUpdate = true;
      list(state);
      wake();
    },
    /** A damaged piece: it flies over, fails the check and is thrown away. */
    spoil(to, from, p) {
      if (still || !seen || document.hidden || thrown.length > 11) return;
      const mesh = new Mesh(plain, new MeshStandardMaterial({ color: COLOURS[from], roughness: 0.7 }));
      mesh.castShadow = true;
      mesh.visible = false;
      scene.add(mesh);
      thrown.push({ mesh, to, from, p, start: now + Math.random() * 300 });
      wake();
    },
    frames: () => renderer.info.render.frame,
  };
}
