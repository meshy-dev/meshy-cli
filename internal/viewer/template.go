package viewer

// pageTemplate is meshy-cli 0.8.8's viewer page, byte for byte, with four
// markers Page fills in: @@TITLE@@ (the file name, HTML-escaped),
// @@IMPORTMAP@@ (the import map with its integrity hashes), @@EXT@@ (the
// model's extension) and @@JSTITLE@@ (the file name as a JavaScript string).
const pageTemplate = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>@@TITLE@@</title>
<style>
html,body{margin:0;height:100%;overflow:hidden;color:#a1a1aa;font:13px/1.4 system-ui,sans-serif;
background:radial-gradient(circle closest-side,#34373c 0,#303338 25%,#27292d 50%,#1e1f20 75%,#191919 100%) #191919}
canvas{display:block;filter:saturate(.92)}
#note{position:fixed;left:12px;bottom:10px;pointer-events:none}
</style>
<script type="importmap">@@IMPORTMAP@@</script>
<script>setTimeout(() => { const n = document.getElementById("note"); if (n.textContent.endsWith("loading…")) n.textContent += " (the viewer loads three.js from cdn.jsdelivr.net)"; }, 15000);</script>
</head><body><div id="note">@@TITLE@@ · loading…</div>
<script type="module">
import * as THREE from "three";
import { OrbitControls } from "three/addons/controls/OrbitControls.js";
import { GLTFLoader } from "three/addons/loaders/GLTFLoader.js";
import { RGBELoader } from "three/addons/loaders/RGBELoader.js";
import { mergeVertices } from "three/addons/utils/BufferGeometryUtils.js";
const note = document.getElementById("note");
const renderer = new THREE.WebGLRenderer({ antialias: true, alpha: true });
renderer.setPixelRatio(Math.min(devicePixelRatio, 2));
renderer.toneMapping = THREE.NeutralToneMapping;
renderer.toneMappingExposure = 0.85;
renderer.shadowMap.enabled = true;
renderer.shadowMap.type = THREE.PCFSoftShadowMap;
document.body.prepend(renderer.domElement);
const scene = new THREE.Scene();
scene.environmentIntensity = 1;
scene.environmentRotation.y = THREE.MathUtils.degToRad(159);
const camera = new THREE.PerspectiveCamera(35, 1, 0.01, 1000);
const controls = new OrbitControls(camera, renderer.domElement);
controls.enableDamping = true;
controls.dampingFactor = 0.12;
const clock = new THREE.Clock();
let mixer;
new RGBELoader().load("/env.hdr", (t) => { t.mapping = THREE.EquirectangularReflectionMapping; scene.environment = t; });
new GLTFLoader().load("/model@@EXT@@", (gltf) => {
  const root = gltf.scene;
  // A file without materials (an untextured preview) would get glTF's default: white, fully metallic. Show it as matte clay.
  const clay = !gltf.parser.json.materials?.length;
  root.traverse((o) => {
    if (!o.isMesh) return;
    o.castShadow = true;
    o.receiveShadow = true;
    // glTF asks the viewer to compute normals a file leaves out; smooth ones suit a sculpted mesh.
    if (!o.geometry.attributes.normal) { o.geometry = o.geometry.index ? o.geometry : mergeVertices(o.geometry); o.geometry.computeVertexNormals(); }
    if (clay) o.material = new THREE.MeshStandardMaterial({ color: 0xd4d4d4, roughness: 0.7, metalness: 0, vertexColors: !!o.geometry.attributes.color });
  });
  const box = new THREE.Box3().setFromObject(root);
  root.position.sub(box.getCenter(new THREE.Vector3()));
  scene.add(root);
  const size = box.getSize(new THREE.Vector3()), r = size.length() / 2, floor = -size.y / 2 - 0.015 * r;
  scene.add(new THREE.AmbientLight(0xffffff, 0.3));
  const spot = new THREE.SpotLight(0xffffff, 1.5, 0, 0.6, 1, 0);
  spot.position.set(r, 2 * r, r);
  const point = new THREE.PointLight(0xffffff, 1, 0, 0);
  point.position.set(-2 * r, -0.5 * r, -2 * r);
  const key = new THREE.DirectionalLight(0xffffff, 2);
  key.position.set(-1.75, 15, 7).setLength(4 * r);
  key.castShadow = true;
  key.shadow.intensity = 0.45;
  key.shadow.mapSize.set(2048, 2048);
  key.shadow.bias = -0.0005;
  Object.assign(key.shadow.camera, { left: -2 * r, right: 2 * r, top: 2 * r, bottom: -2 * r, near: 0.01, far: 10 * r });
  const ground = new THREE.Mesh(new THREE.PlaneGeometry(1, 1), new THREE.ShadowMaterial({ opacity: 0.37 }));
  ground.rotation.x = -Math.PI / 2;
  ground.position.y = floor;
  ground.scale.setScalar(Math.max(2.4 * Math.max(size.x, size.z), 3 * r));
  ground.receiveShadow = true;
  scene.add(spot, point, key, ground);
  const fit = (1.4 * Math.max(size.x, size.y, size.z)) / (2 * Math.tan(THREE.MathUtils.degToRad(35) / 2));
  camera.position.set(3, 3, 10).setLength(fit);
  camera.near = fit / 100;
  camera.far = fit * 100;
  controls.minDistance = 0.1 * fit;
  controls.maxDistance = 10 * fit;
  controls.update();
  if (gltf.animations.length) { mixer = new THREE.AnimationMixer(root); mixer.clipAction(gltf.animations[0]).play(); }
  note.textContent = @@JSTITLE@@;
  resize();
}, undefined, () => { note.textContent = "Could not load the model."; });
function resize() {
  const w = innerWidth, h = innerHeight;
  camera.aspect = w / h;
  camera.updateProjectionMatrix();
  renderer.setSize(w, h);
}
addEventListener("resize", resize);
resize();
renderer.setAnimationLoop(() => { mixer?.update(clock.getDelta()); controls.update(); renderer.render(scene, camera); });
</script></body></html>
`
