# Architecture

SimpleFPS is written in Go syntax and compiled by [GoFront](https://github.com/seriva/gofront) — to a seamless hybrid of JavaScript (ES modules) and WebAssembly (WasmGC). Collision, physics, animation, and asset decoding (`assets/decoder`) run in WebAssembly, mathx compiles to both targets, and the remaining packages run in JavaScript. Everything under `app/src` is a Go package or a `.templ` UI component; there is no hand-written JavaScript in the app. This document describes how the packages fit together, what each one owns, and the invariants the code is held to. Design history lives in `plans/`.

## Package Layout

```
app/src/
├── main.go                  # package main: boot sequence
├── engine/                  # package engine: composition root, frame loop
│   ├── mathx/               # Vec3/Mat4/Quat/Transform/BoundingBox (target: both)
│   ├── collision/           # trimesh + octree, raycasts (target: wasm)
│   ├── physics/             # FPS controller, dynamic bodies (target: wasm)
│   ├── systems/             # camera, settings, console, input, stats, sound, network
│   ├── animation/           # skeletons, clips, animation player (target: wasm)
│   ├── rendering/           # WebGPU backend, Renderer, passes, pipelines, WGSL, materials, meshes
│   │   └── fakegpu/         # in-memory GPUDevice recorder for headless tests
│   ├── scene/               # entities, culling, light grid, draw-list provider
│   └── assets/              # mesh/animation/material/resource-list parsing, ResourceManager
│       └── decoder/         # binary reader, .bmesh/.sbmesh/.banim parsing (target: wasm)
└── game/                    # gameplay, UI (.templ), state machine, multiplayer
```

### Dependency direction

```mermaid
flowchart TD
    main --> game --> engine
    game --> scene
    game --> assets
    engine --> rendering
    scene --> rendering
    scene --> animation
    assets --> rendering & animation
    rendering --> mathx
    scene --> mathx & collision & physics & systems
    animation --> mathx
    systems --> mathx
    physics --> mathx & collision
    collision --> mathx
    assets --> systems
```

Rules the graph encodes:

- `mathx` imports nothing; it is the one leaf everything else may use. `collision` imports only `mathx`; `physics` only `mathx` and `collision`; `animation` only `mathx` and `gofront/shared`; `assets/decoder` imports only `animation`. Those five packages contain no browser code and are the WebAssembly side of the build.
- `assets/decoder` owns every binary decoder (`BinaryReader`, `ParseBinaryMesh`, `ParseBinaryAnimation`); engine leaf packages only define the data types the decoders fill (`assets` wraps them for high-level resource management).
- `rendering` imports only `mathx`. It never sees `scene`, `systems` or settings; the renderer is fed through `SceneSource`, `CameraView` and `RenderOptions`. It is the only package that touches WebGPU; `rendering/fakegpu` is test-only and imported by `_test.go` files alone.
- Engine packages never import `game`. `game` and `main` may import anything.
- Settings (`systems.ActiveSettings`) are read in `engine` and `game` only. `engine.RenderFrame` copies them into `rendering.RenderOptions` once per frame; that is the only path settings take into rendering.

GoFront requires relative import paths (`"../mathx"`); that is a toolchain constraint, not a style choice.

### Compile targets

Each package declares where it runs with a `//gofront:target` directive on its first line (default `js`):

| Package | Target | Why |
|---|---|---|
| `mathx` | `both` | Pure float math used on both sides; the JS copy serves JS packages, the WASM copy is linked into `collision` and `physics`. Struct types cross the boundary as live views, so a `*mathx.Vec3` made in JS can be passed straight into WASM. |
| `collision` | `wasm` | Octree traversal and ray/triangle tests are the hottest loop in the game; WASM keeps them branch-predictable and allocation-free. |
| `physics` | `wasm` | The controller and body steps raycast many times per fixed step; keeping them next to `collision` means those raycasts never cross the boundary. Only the per-frame camera-pose handoff and the `OnBounce`/`OnLand` callbacks do. |
| `animation` | `wasm` | Pose sampling is a pure float loop; the per-joint world/skin matrix chain runs on WebAssembly SIMD (`F32x4` columns, see [Animation](#animation)). The 64-joint palette is published through a `gofront/shared` buffer (`animation.SkinMatrices`) that JS reads without a copy; `SkinnedMeshEntity.Update` copies it into its own bone slice (a plain float loop). The full skinned frame runs 2.1× the pre-SIMD hybrid build (A/B, median of 5). |
| `assets/decoder` | `wasm` | Binary asset parsing (`.bmesh`, `.sbmesh`, `.banim`) using pure Go `encoding/binary` without DataView marshalling overhead (14–17× speedup). |
| everything else | `js` | Talks to the DOM, WebGPU, PeerJS. |

- **Cross-target determinism:** Code in `both` packages (`mathx`) is emitted by the JS backend in strict mode (`Math.fround` on `float32` arithmetic, integer wrapping, divide-by-zero panics, bounds-checked slice indexes and nil-checked field accesses), guaranteeing identical results, and the same index-out-of-range and nil-dereference panics, between the JS copy and the WASM copy (a method call on a nil pointer still fails with a JS `TypeError` in the JS copy).
- **No package-level mutable state:** `both` packages must not have mutable package-level variables since JS and WASM maintain separate module copies.
- `gofront build` emits `app.js` plus one `app.wasm` that bundles every `wasm`/`both` package; the JS facades for `collision`, `physics`, `animation` and `assets/decoder` are generated, so callers see ordinary Go types. Hot calls must still obey the boundary rules in [Performance Invariants](#performance-invariants).
- **Measured (Node 25, `npm run bench`, same code compiled `--js-only` vs hybrid):** closest-hit raycasts against a 2048-triangle octree floor run at 1.1–1.15× JS throughput; the full FPS-controller fixed step (pose in, `Update` + `MoveWithCamera` + `SyncCamera`, pose out) at 2.3–2.4× (≈105k vs 45k frames/s); one 64-joint skinned-character frame (player update + skinning + palette copy-out) at 1.1–1.3× before the SIMD change — since then the hybrid frame is ≈ 2.1× faster (`npm run bench -- --ab` against the pre-SIMD source), and the `--js-only` comparison is no longer meaningful for skinning because the all-JS build lowers `F32x4` to its allocating fallback (≈ 409 µs vs ≈ 4.2 µs per frame); binary asset decoding (`.bmesh`, `.banim`) at 14–17×. `app.wasm` (`mathx` + `collision` + `physics` + `animation` + `assets/decoder`) is ≈130 kB unoptimised and ≈104 kB after `--release` (`wasm-opt -O3 --gufa`, −20%).

## Boot and Frame Loop

`main.boot()` runs once:

1. `systems.ActiveSettings.Load()`; mount console, construct `eng := engine.New()` and `app := game.NewApp(eng)`, and mount menus, HUD, and loading screen (`app.Mount(...)`).
2. `eng.Init(onReady)` → `InitBackend` requires `navigator.gpu`; without it the engine stays unready and `onReady` still fires so the UI can report the failure. On success `InitWithBackend` creates `eng.Camera` and `eng.Renderer` (`Renderer.Init`: bind-group layouts, every pipeline, render targets, rings), registers console commands (`rscale`, `stats`, `settings`, `sstore`, `tnc`, `tbv/twf/tlv/tsk`) and the resize listener.
3. `eng.Input.Attach()`; `eng.Resources.Init(backend)` and `Load(coreResources)`.
4. `app.NewDefaultGame()`, `g.Load("demo")` (arena, scene contents), `eng.SetCallbacks(g.Update, g.Multiplayer.Update)`, `g.Init()` (sets `eng.Scene = g.Scene`).
5. `eng.Start()` — returns `ErrNoScene` (also logged to the console) if no scene is installed; otherwise schedules `requestAnimationFrame`.

A missing WebGPU adapter, a failed arena load or a failed `Start` hides the loading screen and shows a dialog that offers a reload. So does losing the GPU device later (see [Backend](#backend)).

Each animation frame (`eng.frameLoop`):

```
FrameStep(now)         eng.Input.Update → alwaysUpdate(dt) → gameUpdate(dt) unless paused → eng.Camera.Update
RenderFrame(t)         copy camera matrices into CameraView, copy settings into RenderOptions,
                       eng.Renderer.Render(cameraView, eng.Scene, renderOptions, t), push Stats to the overlay
eng.Stats.Update
```

`alwaysUpdate` (multiplayer) keeps ticking while the game is paused in a menu; `gameUpdate` does not. Both receive `dt` in seconds, clamped to `engine.MaxFrameTime` (0.1 s).

`game.Game.Update(dt)` accumulates time and runs the simulation at a fixed `FixedDT = 1/120 s`: controller update and move, then projectiles. After the fixed steps it syncs the camera from the controller, updates pickups against the player position, and calls `Scene.Update` (scene entities count time in milliseconds, so this is the one place seconds are converted), which runs entity callbacks, removes dead entities, culls, samples ambient probes and resolves drop-shadow heights for the frame that is about to be rendered.

## Rendering

### Backend abstraction

### Backend

`rendering.Backend` (`rendering/backend.go`) is the only code that talks to WebGPU. It is a thin, typed wrapper over `WebGPUDevice`/`WebGPUQueue`/`GPUCanvasContext` (declared in `rendering/interop.d.ts` as plain interfaces; GoFront's built-in `GPUDevice` type is not used because its runtime type check rejects a standard browser device): lifecycle (`Init` → `requestAdapter`/`requestDevice`/`configure`, `InitWithDevice` for tests, `BeginFrame`/`EndFrame` around one `GPUCommandEncoder` and one `queue.submit` per frame, `Resize`, `Dispose`), resource creation (`CreateBuffer`/`CreateFloatBuffer`/`CreateIndexBuffer`, `WriteBuffer*`, `CreateGPUTexture`/`WriteTexture`/`CopyImageToTexture`/`GenerateMipmaps`, `CreateSampler`, `CreateShaderModule`, `CreateBindGroupLayout`/`CreatePipelineLayout`/`CreateBindGroup`) and canvas geometry (`RenderScale`, `DoFSR`, swapchain vs. render size). There is no generic `RenderBackend` interface and no `any` handles: everything above the backend holds real `GPUBuffer`/`GPUTexture`/`GPURenderPipeline` values. Usage flags, formats and bind-group slots are Go constants in `rendering/gpu.go` so headless tests never need the WebGPU globals.

The backend logs uncaptured WebGPU errors and watches `device.lost`. When the device is lost for any reason other than `Dispose`, `Ready()` turns false, `Renderer.Render` skips frames, and the handler registered with `Backend.OnLost` runs (immediately if the loss came first). The engine uses it to stop the frame loop and call `Engine.OnDeviceLost`, which `main` turns into a reload dialog.

`rendering/fakegpu` is an in-memory `GPUDevice` written in Go. It implements the subset of the WebGPU API the backend uses and records what happens (buffers, textures, pipelines, bind groups, passes, draws, dispatches, writes, submits). `Backend.InitWithDevice(fakeDevice, fakeContext)` wires it in; the `rendering`, `scene`, `engine` and `assets` test suites render real frames against it and assert on pass order, pipeline selection, `ObjectData` contents and resource counts.

### Pipelines and bind groups

Every `GPURenderPipeline` and `GPUComputePipeline` is baked once in `Renderer.Init` (`rendering/pipelines.go`): `geometry`, `skybox`, `skinned-geometry`, `entity-shadows`, `skinned-entity-shadows`, `directional-light`, `point-light`, `spot-light`, `transparent`, `billboard`, `instanced-billboard`, `postprocess-swapchain`/`postprocess-scratch`, `fsr-easu`, `fsr-rcas`, `debug`, `skinned-debug`, plus the `kawase-blur` and `particle-update` compute pipelines and one `mipmap-<format>` blit per texture format. Blend, depth, cull and topology live in the pipeline descriptor; there is no runtime state cache. Double-sided materials use a pipeline's cull-disabled twin (`Pipeline.CullOff`).

All WGSL (`rendering/shaders/*.wgsl`, embedded via `//go:embed` in `rendering/wgsl.go`) shares one four-slot bind-group contract (`GroupFrame`..`GroupLighting` in `gpu.go`):

| Group | Contents | Lifetime |
|---|---|---|
| 0 `frame` | `FrameData` uniform: view/projection matrices, camera position + time, viewport size + procedural-detail flag | one buffer, written once per frame |
| 1 `material` / pass inputs | `MaterialData` uniform + sampler + albedo/emissive/lightmap/noise/reflection textures; for lighting, blur, post-process, FSR and billboards the pass's input textures | cached on the `Material` (rebuilt when a texture changes) or built once per pass in `buildPassResources` |
| 2 `object` | `ObjectData` uniform with a dynamic offset into the 256-byte-slot `ObjectRing` (world matrix, probe, three `params` vec4s, `misc`) + the `BoneRing` storage buffer (`var<storage>` of `mat4x4`) indexed by `misc.x` | one bind group; `Renderer.NextObject()` hands out a slot per draw, `flushRings` uploads both rings in one `writeBuffer` each at the end of the frame |
| 3 `lighting` | `LightingData` uniform (ambient + counts) + `lights` storage buffer (3 `vec4` per light, up to `MaxSceneLights`) | written when the transparent pass has lights to forward-shade |

Skinning matrices and dynamic lights are storage buffers, so there is no per-draw bone upload and no fixed light slot count in the shader. Particle emitters own `particles`/`particle-instances`/`particle-curve` storage buffers that the `particle-update` compute shader advances inside the frame's compute pass; the `instanced-billboard` pipeline then draws the instance buffer directly.

### Frame

`Renderer.Render(cam, scene, opts, time)` is the only code that knows pass order, pipeline selection and GPU state. The scene hands it culled draw lists; each `Drawable` fills an `ObjectData` slot and issues its draw. Every pass is an explicit `GPURenderPassDescriptor` with its own load/store ops; nothing is lazily bound.

| Pass (label) | Target | Pipelines | Scene lists | Notes |
|---|---|---|---|---|
| `gbuffer` | G-buffer + depth, viewport depth 0.1–1.0 | `skybox`, `geometry`, `skinned-geometry` | `Skyboxes`, `Meshes`, `FPSMeshes`, `SkinnedMeshes` | Clears to ambient. FPS meshes drawn opaque here so they occlude like world geometry. Counts meshes/triangles. |
| `shadow` | shadow buffer (R8) | `entity-shadows`, `skinned-entity-shadows` | `Meshes`, `SkinnedMeshes` | Flattened drop shadows at each caster's resolved ground height; skipped when nothing casts. |
| `fps-geometry` | G-buffer, viewport depth 0.0–0.1 | `geometry` | `FPSMeshes` | Redraws view models in the near range so they layer over the world. |
| `lighting` | light buffer, additive | `directional-light`, `point-light`, `spot-light` | `DirectionalLights`, `PointLights`, `SpotLights` | Sorts point/spot lights by `LightScore` (intensity / distance²) once per frame; counts lights. Then Kawase-blurs the light buffer in a compute pass. |
| compute | storage buffers | `particle-update` | `ParticleEmitters` | `Drawable.Simulate` per emitter; one `dispatchWorkgroups` per emitter (64 particles per workgroup). |
| `transparent` | light buffer, alpha blend / additive | `transparent`, `billboard`, `instanced-billboard` | `Transparent`, `Billboards`, `ParticleEmitters` | Sorted lights are packed into the `lights` storage buffer for forward shading; skipped when all three lists are empty. |
| compute | emissive ↔ scratch | `kawase-blur` | — | `EmissiveIterations` ping-pong dispatches (odd counts add a copy-back). |
| `postprocess` / `postprocess-scratch` | swapchain, or scratch when FSR is on | `postprocess-*` | — | albedo × (lighting + emissive) + shadows + bloom + gamma + lens dirt + FXAA. |
| `fsr-easu`, `fsr-rcas` | FSR target → swapchain | `fsr-easu`, `fsr-rcas` | — | Only when `DoFSR`: upscale then sharpen. |
| `debug` | swapchain | `debug`, `skinned-debug` | all | Bounding boxes (colour per list), wireframes, light volumes, skeletons, per `Renderer.Debug`; pass is skipped when every toggle is off. |

G-buffer layout:

| Attachment | Format | Content |
|---|---|---|
| 0 | RGBA16F | World-space position |
| 1 | RGBA8 | Octahedral-encoded world normal |
| 2 | RGBA8 | Albedo; `a` = lightmap flag (1 = lightmapped/skybox, dynamic lights skip it) |
| 3 | RGBA8 | Emissive |

`RenderStats` (`MeshCount`, `LightCount`, `TriangleCount`) is reset in `Render` and read field-by-field by the stats overlay. `CaptureSnapshot` renders one frame and returns the canvas as a JPEG data URL.

### Baked lighting

- **Lightmaps** on static arena geometry: an RGB atlas multiplied into albedo in the geometry pass; such surfaces are flagged in `color.a` so dynamic lights do not double-light them.
- **LightGrid** (`scene/lightgrid.go`): a 3-D grid of RGB probes sampled on the CPU with trilinear interpolation and precomputed strides. `Scene.Update` samples it at every visible mesh's position into the entity's `Probe` cache; `Draw` writes it into the `ObjectData` probe slot. When a grid is loaded `Scene.Ambient` is black and the probe carries the ambient term.
- **Procedural detail**: static geometry layers parallax detail from a procedural noise texture (`rendering/noise.go`), toggled through `RenderOptions.ProceduralDetail`.

## Scene

`scene.Scene` is the entity registry and spatial side of the engine: it owns entity lifetime, runs updates, culls against the camera frustum, merges static geometry for raycasts, and fills the draw lists the renderer consumes. It never binds a shader or sets GPU state.

### Entity vs Drawable

```go
// package scene — what the Scene needs from every entity
type Entity interface {
    GetBase() *EntityBase
    Update(frameTime float32) bool   // false = remove
    Dispose()
}

// package rendering — what a pass needs from something it draws
type Drawable interface {
    Draw(r *Renderer, mode MaterialMode)
    DrawShadow(r *Renderer)
    DrawWireframe(r *Renderer)
    DrawSkeleton(r *Renderer)
    Simulate(r *Renderer, pass GPUComputePassEncoder)   // GPU-side updates (particles)
    Bounds() *mathx.BoundingBox
    TriangleCount() int
    CastsShadow() bool
}
type LightDrawable interface {
    Drawable
    LightScore(camPos *mathx.Vec3) float32
    AddToLighting(data *LightingData) bool
}
```

Concrete entity types implement `Entity` plus whichever drawing interface their kind needs; lights implement `LightDrawable`. `EntityBase` holds `Type`, `Visible`, `CastShadow`, `IsStatic`, `AnimationTime`, `BaseMatrix`/`AniMatrix`, `BoundingBox` (nil = always visible), `Collider` (`*collision.Trimesh` for dynamic raycasts), `UserData`, and the optional update `Callback`. Mesh-only per-frame state lives on `MeshEntity`/`SkinnedMeshEntity` as `Shadow shadowState` (resolved ground height, skinned re-sample tracking) and `Probe probeCache` (ambient probe RGB).

Every entity has an explicit `Base EntityBase` field and `GetBase()`. Entities also embed the empty `drawDefaults`, whose promoted no-op `DrawShadow`/`DrawWireframe`/`DrawSkeleton`/`Simulate` and `TriangleCount() == 0`/`CastsShadow() == false` cover the `Drawable` methods an entity does not override. Struct-typed fields are cloned on assignment, so callers mutate `e.Shadow.Height = …` in place and never copy the struct out.

Entity types and constructors:

| Type | Constructor | Draws in |
|---|---|---|
| `TypeMesh` | `NewMeshEntity` | world geometry, shadows, transparent (translucent materials) |
| `TypeFPSMesh` | `NewMeshEntity(TypeFPSMesh, …)` | world + FPS geometry |
| `TypeDirectionalLight` | `NewDirectionalLightEntity` | lighting (screen quad) |
| `TypePointLight` / `TypeSpotLight` | `NewPointLightEntity` / `NewSpotLightEntity` (degrees) | lighting (sphere / cone volumes) |
| `TypeSkybox` | `NewSkyboxEntity` | world geometry (depth off) |
| `TypeSkinnedMesh` | `NewSkinnedMeshEntity` | world geometry, shadows |
| `TypeAnimatedBillboard` | `NewAnimatedBillboardEntity(position, *BillboardConfig)` | transparent (additive) |
| `TypeParticleEmitter` | `NewParticleEmitterEntity` | compute (`Simulate`), transparent (one instanced draw) |

Entities never reach back into the scene; camera- and scene-dependent values are written onto them before drawing (`SkyboxEntity.CameraPosition`, `AnimatedBillboardEntity.CameraView`, probe colour, shadow height).

### Scene API

```go
s := scene.NewScene(camera)
s.AddEntity(e) / s.AddEntities(list) / s.RemoveEntity(e)
items, n := s.GetEntities(scene.TypeMesh)          // all entities of a type
items, n := s.VisibleMeshes()                      // culled this frame
items, n := s.VisibleSkinnedMeshes()
s.Update(frameTimeMs)                              // callbacks → removal → culling → probes → shadow heights
s.Pause(true)

s.AddStaticGeometry(meshEntity); s.FinalizeStaticGeometry()   // bake into one Trimesh
s.Raycast / RaycastStatic / RaycastDynamic(fx, fy, fz, tx, ty, tz, opts)
s.SetAmbient(r, g, b); s.Ambient(out); s.AmbientAt(pos, out); s.LightGrid()
```

Lists return `(items, count)` over fixed-capacity backing arrays — iterate to `count`, never `len(items)`. `Scene.StaticWorld()` (a `*collision.StaticWorld` over the merged static trimesh) implements `physics.RaycastProvider`; the game hands it to the `FPSController` and `DynamicBody` instances it creates. Nothing is registered through globals.

### Per-frame visibility

`Scene.UpdateVisibility` (called from `Update`) clears the draw lists, tests each entity's `BoundingBox` against `Camera.FrustumPlanes`, and pushes survivors into the `rendering.DrawList`/`LightList` for their type plus two typed buckets (`visibleMeshes`, `visibleSkinned`) the scene post-processes itself. After culling it:

- samples the ambient probe for every visible mesh, FPS mesh and skinned mesh;
- builds the `Transparent()` list: visible meshes with translucent materials sorted back to front by clip-space `w`;
- resolves drop-shadow heights: casters sorted by screen size, at most `shadowRaycastBudget = 16` static raycasts per frame; skinned casters re-sample every 3 frames or after moving more than 0.2 units.

The lists alias scene-owned storage and are valid until the next `Update`; passes must not add or remove entities mid-frame.

### Static geometry and raycasts

`AddStaticGeometry` bakes an entity's mesh into one world-space `collision.Trimesh` (with per-triangle double-sided flags for translucent/double-sided/alpha materials); `FinalizeStaticGeometry` builds its octree. `RaycastStatic` queries that trimesh, `RaycastDynamic` the colliders of non-static entities, `Raycast` both. Results are written into caller-provided `RaycastResult`s.

## Animation

`animation.Skeleton` holds joints with inverse-bind matrices; a `Pose` is flat per-joint local position/rotation arrays. `assets.ParseBinaryAnimation` reads clips (with optional per-frame bounds used for culling), `AnimationPlayer.Update(dtSeconds)` samples them, and `Skeleton.ComputeSkinningMatrices(pose)` writes world × inverse-bind per joint into the shared `animation.SkinMatrices` buffer for the first `Skeleton.SkinJointCount()` joints (`JointCount` clamped to `MaxSkinJoints` = `rendering.MaxJoints` = 64). It returns nothing, because an `int` return across the boundary allocates ≈ 24 B per call on GoFront 1.7.0; `SkinnedMeshEntity` reads `SkinJointCount()` once at construction. `SkinnedMeshEntity.PlayAnimation` drives the player and `Draw` appends the matrices to the renderer's `BoneRing` storage buffer, recording the base index in `ObjectData.misc.x`.

**Skinning data layout.** The world chain runs on WebAssembly SIMD. Each skeleton's matrices are also kept packed as `mat4c` (`animation/mat4c.go`: four `simd.F32x4` columns, column-major like `mathx.Mat4`), in an unexported `skeletonPack` with `invBindC` (built once from `InverseBindMatrices` in `NewSkeleton`) and `worldC`. `computeWorldMatrices` builds each joint's local matrix from the pose's quaternion as four `F32x4` columns and chains it onto the parent with `mulMat4c`, which multiplies in `mathx.Mat4Multiply`'s operation order, so the results are bit-identical to the scalar path (`skeleton_test.go` checks fixtures captured from it). `ComputeSkinningMatrices` multiplies `worldC` by `invBindC` column by column and stores each result column straight into `SkinMatrices` with `simd.StoreF32x4` (no scratch matrix, no 16-float copy loop). The exported `[]mathx.Mat4` fields (`InverseBindMatrices`, and the slice `GetWorldMatrices` returns) stay as the boundary API; `GetWorldMatrices` (the debug skeleton path) unpacks `worldC` into its `[]mathx.Mat4` only when it is called. `Skeleton` refers to its pack by index into the package-level `_packs` (one per `NewSkeleton`, kept for the module's lifetime) because GoFront 1.7.0 classifies every field of an exported wasm struct for the boundary, unexported ones included, and `F32x4` cannot cross it. The packed scratch matrix for the local joint is a package-level `var _scratchC mat4c`.

## Math, Collision and Physics

`mathx` is pure data and arithmetic: `Vec3`/`Mat4`/`Quat`/`Transform` with out-parameter math and `BoundingBox`. `collision` owns the world geometry queries: `Trimesh` + `Octree`, `Ray`/`RayOptions`/`RaycastResult`. `physics` owns the movers: `FPSController` (capsule movement, stepping, grounding, noclip) and `DynamicBody` (projectiles, pickups). Anything that needs the world passes it in: controllers and bodies hold a `RaycastProvider`. Because `physics` runs in WASM, the provider must be implemented in WASM too (`collision.StaticWorld`; GoFront rejects JS types implementing a wasm interface), so per-step raycasts never cross the boundary. The controller owns its `CameraPose` (position, direction, up) by value: the game copies the camera in before the fixed steps (`syncCameraIn`), calls `MoveWithCamera`, which derives the XZ forward/right axes from the pose, and copies position/up back out after `SyncCamera` (`syncCameraOut`). Projectile bodies call back into JS through `OnBounce`/`OnRest`.

## Systems and Assets

`systems` groups the engine-level services: `Camera` (projection/view/frustum planes), `EngineSettings` (`ActiveSettings`, persisted to `localStorage`), `ConsoleManager` (`GlobalConsole`: logging and the command registry — always log through it, never `console.*`), `InputManager` (owned by `engine.Engine`, including the `.templ` virtual controls on mobile), `StatsOverlay` (owned by `engine.Engine`), `Sound` and `Network` (see below).

`assets.ResourceManager` (owned by `engine.Engine`) fetches, decodes and caches assets by path, choosing the decoder by extension (`.webp` textures, `.mesh`/`.bmesh` meshes, `.smesh`/`.sbmesh` skinned meshes, `.banim` clips, `.mat` material libraries, `.sfx` sounds, `.list` resource lists loaded recursively, raw `.bin`). `ParseBinaryMesh` decodes the binary mesh format including the skinning section. Generated assets under `app/resources/` come from the converters in `scripts/` and are never hand-edited.

## Game

`game.App` owns the game shell (`StateManager`, `UIManager`, `HUD`, `LoadingManager`, `UpdateManager`) and wires them against an `*engine.Engine`. `game.Game` composes the gameplay systems — `Arena` (map, spawn points, lights, static geometry), `PlayerState`, `WeaponSystem`, `ProjectileSystem`, `PickupSystem`, `Controls`, `Multiplayer` — around one `scene.Scene` and the engine camera. UI (`menus`, `hud`, `loading`, `console`, `stats`, `virtual_input`) is authored in `.templ` with a plain Go state machine (`StateManager`) and reactive `gom.Signal` bindings; all CSS is in `app/style.css` so `gofront dev` hot-swaps it. Menus are named by the `MenuID` enum (`StateManager.EnterMenu`, `UIManager.Show`). Menu `data-action` values (`uiAction`) and settings-input ids (`setting…`) are constants shared by `menus.templ` and `ui.go`. DOM values across `game` and `engine/systems` use GoFront's typed `gofront/dom` package. DOM drift tests (`TestUIRefsBound`/`TestHUDRefsBound`/`TestLoadingRefsBound`, `TestRenderedScreensHaveNoUnknownKeys`, `TestEveryMenuActionHandled`) check that refs bind, no screen renders `*UNKNOWN KEY*`, and every rendered action is handled. `UpdateManager` handles the PWA service-worker update flow.

## Networking

Multiplayer is **client-authoritative** peer-to-peer over WebRTC via PeerJS (bundled by `gofront prep`, typed in `app/src/dependencies/peerjs.d.ts`). `systems.Network` wraps a PeerJS `Peer` for both roles; `game.Multiplayer` drives it from the engine's `alwaysUpdate` callback so it keeps running while menus are open.

```mermaid
sequenceDiagram
    participant C as Client
    participant H as Host
    loop every 33 ms (NetUpdateIntervalMs)
        C->>H: POS { pos }
        H->>H: store in peers[] slot
        H->>C: STATE { players: [...] }
        C->>C: ease RemotePlayers toward targets
        H->>H: ease RemotePlayers toward targets
    end
```

- Each player simulates its own physics and reports its position; the host relays the full state. Clients never connect to each other.
- `systems.Network` owns the wire format. It validates every incoming payload (`DecodePosition`, `DecodeState`: finite numbers, string ids of at most 64 characters, expected shapes) and hands `game.Multiplayer` only decoded values: a `*mathx.Vec3` per client position on the host, a `*systems.NetState` on clients. Outgoing `POS`/`STATE` packets are reused in place, and `peers` is a fixed-size slice of `peerState`s, so there is no per-packet allocation.
- A host accepts at most `systems.MaxNetPeers` (7) clients and closes further connections; a `STATE` is read up to `systems.MaxNetPlayers` (8) entries.
- `Host` and `Connect` give up after `NetConnectTimeoutMs` (10 s), counted from the call, so an unreachable signalling server also times out.
- If a client loses an established host connection (close or channel error), `Network.OnHostLost` fires and `Multiplayer` ends the session: proxies are removed, pausing works again, and `host`/`join` can be used again. A deliberate `Disconnect` never fires it.
- `RemotePlayer` eases toward the latest target with exponential decay (`RemotePlayerLerpDecay`).

Gameplay sync (pickups, hits, scores) is not implemented; the intended shape is "host as referee": clients claim pickups / report hits, the host confirms and broadcasts the result inside `STATE`.

## Performance Invariants

The frame path — physics step, raycasts, `Scene.Update`, `Renderer.Render`, HUD writes — allocates nothing on the Go side, including the JS→WASM camera-pose handoff in `game.Update` (every boundary signature is numbers and `externref`s, so V8 inlines the calls; `tests/perf/zero-alloc.js` measures ~0.2 B/frame). Heap-growth guards in the `scene` and `rendering` test suites and the `tests/perf/zero-alloc.js` benchmark (raycasts and the controller loop across the JS→WASM boundary, with a 128 B/frame budget) enforce it. The rules that keep it true under GoFront:

- Out-parameter math and caller-provided result buffers; package-level scratch vectors/matrices/slices.
- Fixed-capacity lists with a `Count` and swap-remove; growth only when capacity is exceeded.
- No `[N]T` literals, `append`, reslicing, comma-ok type assertions or struct-value copies on hot paths (all of them allocate in GoFront). Struct-typed fields (`Shadow`, `Probe`, `Stats`, `Debug`) are mutated field-by-field.
- Interface-type assertions (`x.(SomeInterface)`) compile to an unconditional success and must not be used for dispatch; concrete pointer assertions and type switches are fine.
- Method values are emitted unbound, so cross-package hooks are interfaces (`RaycastProvider`, `SceneSource`), never `func` fields assigned from methods.
- `gofront/simd` only in `//gofront:target wasm` packages, only in unexported types and functions, and only behind a measured gate; no `F32x4` crosses the JS↔WASM boundary. In `js` and `both` packages `F32x4` lowers to a frozen 4-number array that allocates on every operation (≈ 4.4 MB new-space and ≈ 145–195 ns/op per 1M mul+add, slower than scalar JS). `scripts/check-simd.js` (in `npm run check`) enforces the package rule; `tests/perf/simd-kernels.js` re-measures the fallback cost and the WASM palette speedup.
- `min`/`max` are builtins in every target and compile to plain comparisons (`Math.min`/`Math.max` in JS); no hand-written helpers.
- Strict-mode checks cost the JS half of `mathx` up to ≈ 3.4× on matrix code. Every function that indexes a `Mat4` with constants starts with `_ = m[15]` for each `Mat4` identifier it indexes (after the alias, for `m := matrix`); GoFront then drops the index checks it proves, leaving one check per matrix. Nil checks on pointer accesses stay. `tests/perf/mathx-js.js` compiles `mathx` exactly as shipped (a `both` package; a forced `js` build has no strict checks) and gates `Mat4Multiply`, `Mat4Invert`, `Mat4FromRotationTranslationScale` and `BoundingBox.TransformInto` at no more than 1.10× and `Vec3.TransformMat4` at 1.15× the baseline compiler's time.
- JS→WASM calls are allocation-free only when V8 can inline them: GoFront binds exports to module constants and crosses every reference as `externref`, so keep boundary signatures to numbers, bools and pointers to structs. Returning struct *values*, passing `any`, or passing `*mathx.Vec3` from JS (copied in and written back per call) across the boundary allocates. Results come back through caller-provided `*RaycastResult`s for that reason, and the controller takes the camera through its WASM-owned `CameraPose` instead of vector parameters.

## Console Commands

| Command | Effect |
|---|---|
| `stats` | toggle the FPS / render-stats overlay |
| `rscale <0.2..1>` | set the render scale and reallocate targets |
| `settings` / `sstore` | dump / persist settings |
| `tnc` | toggle noclip |
| `tbv` / `twf` / `tlv` / `tsk` | toggle bounding volumes / wireframes / light volumes / skeletons (`Renderer.Debug`) |

## Testing

| Command | What runs |
|---|---|
| `npm run check` | Biome (JS files) + `scripts/check-simd.js` (no `gofront/simd` import outside `//gofront:target wasm` packages) + `gofront check app/src/...` |
| `npm test` | `gofront test app/src/...` headless, every package (dual-target `mathx [js]` and `mathx [wasm]`, `collision [wasm]`, `physics [wasm]`, `animation [wasm]`, `assets/decoder [wasm]`); `rendering/fakegpu` stands in for the GPU device so rendering, scene, engine and assets tests render real frames and assert on the recorded commands |
| `npm run test:dom` | the same under jsdom (`window`/`document` present) |
| `npm run test:perf` | `tests/perf/zero-alloc.js`: 100k raycasts under 64 KB of new-space growth; 20k controller frames driven from JS exactly like `game.Update`, under 128 B/frame; 20k SIMD skinning palettes (64 joints, `ComputeSkinningMatrices` on a pre-built pose + copy-out), at most 0.5 B/frame (≈ 0.15 measured; `AnimationPlayer.Update` sampling, ≈ 48 B/frame, is outside the case). Then `tests/perf/simd-kernels.js` (SIMD canary: the 64-joint palette kernel must stay bit-identical and ≥ 3.0× faster with `gofront/simd` than scalar WASM, and `F32x4` in a `js` package must still allocate > 1 MB per 1M ops; the 4-wide triangle kernel runs from GoFront 1.8.0) `tests/perf/ab.js --self-test` (A/B harness, see below) and `tests/perf/mathx-js.js` (`mathx` JS A/B gate, see below); both A/B runs skip without `GOFRONT_BASELINE_DIR`/`BASELINE_SRC` |
| `npm run test:e2e` | `tests/e2e/smoke.spec.js` (Playwright, WebGPU; a Proxy mock device in headless runs): boot → menu → rendered frame |
| `npm run test:all` | all of the above |

New `.go` code gets a `_test.go` beside it; hot paths get a heap-growth test.

### Perf harness

Absolute timings vary by up to ±7% between process runs of one build, so performance gates compare two builds **in one process** instead of against checked-in numbers. `tests/perf/ab.js` compiles a package twice — side A with `GOFRONT_BASELINE_DIR` (compiler) and/or `BASELINE_SRC` (a worktree of the base branch; its `app/src` is compiled), side B with the current compiler (`GOFRONT_DIR` or the installed one) and tree — then times the sides interleaved over 9 rounds and reports `median(A)/median(B)` per entry (> 1 means B is faster). `--repeat 5` re-spawns the run five times and gates on the median of the five ratios; the default gate is 0.90–1.10 (`--min`/`--max`; `--max Infinity` drops the upper bound). Per-entry overrides are repeatable: `--gate 'NAME>=X'` gates that entry on a lower bound only (e.g. `--gate 'skinning-total>=1.30'` for an expected speedup; quote it, since `>` is a shell redirect), and `--gate NAME=off` reports an entry without gating it (an entry expected to move as a side effect, such as `skinning-world`). An entry whose exports one side lacks (e.g. a baseline that predates it) is reported `B-only`/`A-only` and not gated; the other entries are still measured and gated. Each side drives its build through its own instance of `tests/perf/workloads.js` (separate V8 type feedback) and both sides' data is built after a full GC, because heap layout alone can bias a raycast side by 10–15%; every timed sample starts after a minor GC so allocation-heavy entries do not pay for the other side's garbage. `node tests/perf/ab.js --self-test` is the A/A check on the raycast, controller and skinning paths; `--inject-slowdown X` (test only) stretches side B to prove the gate trips. `node tests/perf/js-vs-wasm.js --ab` (`npm run bench -- --ab`) runs the same comparison on the hybrid build's hot paths — controller, skinning split into `skinning-world` (`GetWorldMatrices`), `skinning-palette` (`ComputeSkinningMatrices` + palette copy-out) and `skinning-total` (a full animated frame), mesh/anim parsing and the SH-Map/SH-Flat raycasts; without `GOFRONT_BASELINE_DIR`/`BASELINE_SRC` it is an A/A run of the current tree. `node tests/perf/mathx-js.js` (median of 5 process runs by default) times the JS half of `mathx` the same way: `Mat4Multiply`, `Mat4Invert`, `Mat4FromRotationTranslationScale` and `BoundingBox.TransformInto` gated at A/B ≥ 0.91, `Vec3.TransformMat4` at ≥ 0.87, and `Vec3.Add`/`Vec3.Normalize` reported only (A/A noise on these few-nanosecond calls is too large to gate); `--min`/`--max` replace those floors with one band for every gated entry, and `--gate` still overrides a single entry. Run it with `GOFRONT_BASELINE_DIR` pointing at the previous GoFront release when bumping the compiler.
