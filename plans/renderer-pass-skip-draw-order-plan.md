# Renderer Pass Skipping & Material-Grouped Draw Order — Design Plan

**Version:** continuous  
**Status:** Draft  
**Related:** G-Buffer Depth Reconstruction (roadmap `Upcoming`, planned, no plan yet) — the excluded half-resolution work connects to it; otherwise None  
**Release note:** Frames now skip the drop-shadow pass when nothing in view casts a shadow, and skip the bloom blur when no glowing surface is in view — less GPU work per frame, most noticeable on mobile. Solid geometry also draws grouped by material, cutting redundant GPU state switches.

---

## Goal

The deferred renderer already skips empty passes for transparents, FPS geometry, particles, debug and FSR, but three per-frame mechanisms run unconditionally: the shadow pass, the lighting pass (plus its Kawase blur), and the emissive blur — 10 full-resolution compute dispatches per frame at the default settings even on frames where nothing casts, emits or lights. This plan skips the two that fire in practice (shadow pass, emissive blur); the lighting skip is excluded (see Scope). The geometry pass also draws in entity-insertion order, so interleaved materials cost a bind-group and pipeline switch per revisit even though opaque draws are depth-tested and order-free.

This plan makes pass execution content-aware in the renderer (dirty tracking for the shadow target, a content gate for the emissive blur), and groups opaque draw order by material (scene-side list sort plus load-time index-group sort). Both are CPU/GPU command-recording and fill savings with no visual change: skipped work produces exactly the content the full pass would have produced.

**Done means:**
- `rendering/rendering_test.go` fakegpu assertions: a zero-caster scene issues no `shadow` pass after its transition frame, and the pass runs again after `AllocateBuffers`; a no-visible-emissive scene issues only the light-blur dispatches (no emissive-blur dispatches); scenes with casters / emissive content are unchanged (controls).
- `scene/scene_test.go` assertions: `HasVisibleEmissive()` is true for a visible emissive mesh, skinned mesh, FPS mesh or skybox and false when culled or absent; a real `Scene` with interleaved-material mesh entities rendered through fakegpu issues the same `SetBindGroupCalls` as the same entities inserted in grouped order, with identical draw/index/pipeline counts.
- `assets/assets_test.go`: loaded meshes (rigid and skinned) have their index groups grouped by material name; `BindMesh` leaves a mesh's group order unchanged (skybox cube contract).
- `npm test`, `npm run test:dom` and `npm run check` pass; `TestRenderFrameDoesNotAllocate` still meets its heap budget; `npm run test:perf` zero-alloc unchanged (sorts allocate nothing per frame).
- `docs/architecture.md` pass table rows for `shadow` and the emissive-blur compute row state the skip conditions, and the `Scene.UpdateVisibility` paragraph states the material-grouped opaque order.

---

## Scope Rule & Boundary Matrix

| Category | Rule | Examples / Members | Reason (Excluded rows) |
|---|---|---|---|
| **In scope: core** | Content-aware pass skipping in the renderer: shadow pass (dirty-tracked) and emissive blur (gated on visible emissive content over every G-buffer-writing list); plus material-grouped opaque draw order (scene-side sort of visible mesh/skinned lists, load-time index-group sort at the one shared decode→GPU copy point) | `rendering/renderer.go`, `rendering/renderpasses.go`, `rendering/drawable.go` (SceneSource), `scene/scene.go`, `scene/drawlists.go`, `assets/meshloader.go` (`copyMeshArrays`) | |
| **Excluded: deferred** | Lighting-pass + light-blur skip when no lights are visible | | The only shipped arena (`demo`, loaded at boot `main.go:66`) always adds a directional sun (`arena.go:308`), so `DirectionalLights()` is never empty during play. A correct skip also needs two extra invalidation sources: the transparent pass draws into the same Light target with `loadOp=load` (review probe R2), and the lighting clear value is the per-frame ambient (`renderpasses.go:211-213`), which changes when a light grid loads. User decision 2026-12-18 |
| **Excluded: deferred** | Half-resolution Light/Shadow targets | Shadow and transparent passes depth-test against the full-resolution `Depth` texture; a half-res viewport against a full-res depth attachment rasterizes only the top-left quadrant (broken occlusion). Needs its own design (separate targets/depth or target split); benchmark-gated follow-up, connects to the roadmap's G-Buffer Depth Reconstruction | |
| **Excluded: deferred** | Light-blur skip when only a directional sun is present | The light texture carries lightmap-flag discontinuities (`directional_light.wgsl` returns black where `color.a > 0.5`); blurring them is not lossless to skip, and `arena.go:308` adds the sun whenever configured | |
| **Excluded: deferred** | Light draw-call consolidation into a storage-buffer loop | Volume-mesh draws already bound fragment work with `discard`; consolidation trades fragment work for draw calls. Needs a profiling gate first | |
| **Excluded: deferred** | Per-index-group culling, occlusion culling, LOD | Arena scenes are small; culling depth is a future design of its own | |
| **Excluded: deferred** | Anisotropic filtering as a user setting | Hardcoded at 16 (`systems/settings.go:52`); exposing it is a settings/UI change, not a renderer mechanism, and lowering it trades image quality for sampling cost | |
| **Excluded: nit** | Swapchain `createView` caching, stats-overlay string churn, dead `[]float32` copy branch in `toBufferSource` | Verified dead on the JS target (probe P6) / speculative / visible-only; dead code is a Nit per conventions-core → PR body, not a task | |
| **Excluded: duplicate** | G-buffer depth reconstruction | Already a separate roadmap entry; not duplicated here | |

---

## Verified Gaps & Baseline Audit

Probes ran against `rendering/fakegpu` in `.probes/` (throwaway, removed after recording; `gofront test .probes/ -v`). Review probes (R*) ran in `.probes/engine/{rendering,mathx}` copies with a `zprobe_test.go` added (`npx gofront test .probes/engine/rendering/ -v -run Probe`). Settings defaults cited from `systems/settings.go`: `EmissiveIteration: 6` (:59), `LightBlurIterations: 4` (:62).

**Root 1 — `unconditional-pass-run`**: `Renderer.Render` opens the shadow pass, the lighting pass and both Kawase blurs every frame with no content check (`renderpasses.go:234-241` Render sequence, `:309` shadowPass, `:353` lightingPass, `:368` light blur, `:240` emissive blur). The early-out pattern exists for five sibling passes but was never applied to these; and because a skipped shadow target would keep stale content, the shadow skip needs dirty tracking the renderer does not have. The lighting pass is a sibling with extra writers (transparent pass) and a per-frame clear value; it is excluded (Scope).

| Area | Finding | Evidence & Probe Reference |
|---|---|---|
| Blurs | 10 `kawase-blur` dispatches per frame on an empty scene (4 light + 6 emissive) — runs regardless of lights or emissive content | Probe P1 `TestProbeBlurRunsUnconditionally` → "kawase-blur dispatches on an empty scene: 10"; re-run R1 `TestProbeEmptySceneBaseline` (light 4, emissive 6) → `dispatches=10`; `renderpasses.go:240,368` |
| Shadow pass | Pass opens every frame with zero casters (clear + per-entity early-outs only) | Probe P2 `TestProbePassesOnEmptyScene` → passes `[gbuffer shadow lighting compute compute postprocess]`; R1 reproduces the same list; `renderpasses.go:309`; `docs/architecture.md:131` claims "skipped when nothing casts" — true per-entity, false per-pass. Shadow target is written only by `p.shadow` (`renderpasses.go:113-115`) with a constant white clear |
| Emissive blur sources | Emissive target is cleared by `gbuffer` each frame and written only by `geometry_fragment.wgsl` when `materialData.flags.y == 1` (`EmissiveTexture != nil`, `material.go:37`). That fragment is shared by the `geometry`, `skybox` (`pipelines.go:307`, module `geo`) and `skinned-geometry` pipelines (`wgsl.go:121,124`), so `Skyboxes`, `Meshes`, `FPSMeshes`, `SkinnedMeshes` can all write emissive | Code read; transparent/billboard shaders write only the Light target (`transparent.wgsl:27-28` adds emissive into its colour) |
| Lighting pass (excluded) | Pass opens every frame with zero lights of any kind | Probe P2 (same run) → `lighting` present on empty scene; `renderpasses.go:353` |
| Lighting pass shares its target (excluded) | Transparent pass draws into `r.Light` with `loadOp=load`; the lighting pass `clear` is the only per-frame reset of that target | Probe R2 `TestProbeLightTargetSharedWithTransparent` (zero lights + 1 billboard) → passes `[gbuffer shadow lighting compute transparent compute postprocess]`; "transparent attachment view==Light.View: true loadOp=load; lighting loadOp=clear view==Light.View: true"; `renderpasses.go:124-129` |
| Lighting clear value (excluded) | Lighting clears to the per-frame ambient, which flips to black when a light grid loads | `renderpasses.go:211-213` sampleAmbient; `scene.go:309-315` Ambient |
| Lighting skip reachability (excluded) | Shipped play always has a directional light | `main.go:66` loads `demo` at boot; `arenas/demo/config.arena` has `"directional"`; `arena.go:308` adds it |
| Controls (passing siblings) | `transparent`, `fps-geometry`, particle compute and `debug` passes early-out; FSR is conditional | Probe P2 → `transparent` absent on empty scene; `renderpasses.go:288,296` fpsGeom, `:388` simulateParticles, `:492` debugPass toggles, `:242` fsrPass conditional |
| Material churn | Interleaved index groups cost one extra `setBindGroup` per revisit; grouped order does not | Probe P4 `TestProbeMaterialChurn` → interleaved [a,b,a]: bindGroups=12, grouped [a,a,b]: bindGroups=11, identical draws=4/indexBuffers=3/pipelines=2; `mesh.go:158` drawGroups binds per group, `renderer.go:356` BindMaterial skips only a repeat of the bound bind group |
| Draw order source | Draw lists fill in entity-insertion order | `scene/drawlists.go:136` addVisible pushes `s.meshes`/`s.skinnedMeshes` during entity iteration; no material locality anywhere |
| Skinned sibling | Same `drawGroups` mechanism reaches skinned meshes | `skinnedmesh.go:75` SkinnedMesh.Draw → `m.drawGroups`; `scene/drawlists.go:151` pushes skinned in iteration order |
| Load-time group order: shared point | Every loaded rigid and skinned mesh (JSON and binary decoders) passes through `copyMeshArrays` (`assets/meshloader.go:118`, called by `BuildMesh` :135 and `BuildSkinnedMesh` :148) | Code read |
| Load-time group order: unsafe point | `bindMeshMaterials` re-runs on every material load for every tracked mesh (`resources.go:422-424`) and on `BindMesh`; the shared skybox cube (`Shapes.SkyBox`, `app.go:69`) is renamed per arena by group **index** (`skyboxentity.go:26-27`) then `BindMesh`ed (`arena.go:315-317`). Sorting there would reorder the cube's faces by name and scramble them on the next arena load | Code read |
| Transparent exclusion | Transparent list must stay back-to-front | `scene/drawlists.go:179` buildTransparent sorts by clip-space w — order is required, not churn |

**Root 2 — `full-res-smooth-targets`** (excluded, blocker recorded): Light and Shadow are allocated at full render resolution (`renderer.go:223-224`) and post-processing reads them with pixel-exact `textureLoad` (`post_processing.wgsl:19,27`). Halving them is structurally blocked: the shadow pass (`renderpasses.go` `p.shadow`) and transparent pass (`p.transparent`) both depth-test against the full-resolution `Depth` attachment, so a half-res viewport would rasterize only one quadrant. Recorded as an Excluded row, not a gap to fix here.

**Minor (excluded nits, probed for the record):**

| Area | Finding | Evidence & Probe Reference |
|---|---|---|
| Swapchain view | One `createView` allocation per frame | Probe P5 `TestProbeSwapchainViewPerFrame` → delta 5 over 5 frames; `backend.go` BeginFrame |
| Buffer upload | `toBufferSource` `[]float32` copy branch is dead on the JS target | Probe P6: `gofront .probes/tbuffer` emits `new Float32Array(4)` for `make([]float32, 4)` → `ArrayBuffer.isView` true → early return; AGENTS.md: rendering is JavaScript-only |

---

## Approach

### 1. Architecture & Design Decisions

**Phase 1 — content-aware pass skipping (root 1).**

- **Content signals.** Shadow: the renderer counts `CastsShadow()` across `scene.Meshes()` and `scene.SkinnedMeshes()` itself — the lists it already pulls, no SceneSource change; the count is conservative (a caster with an unresolved shadow height still runs the pass, exactly as today's per-entity early-out does), so it can never under-count. Emissive: the renderer cannot see materials, so `SceneSource` gains `HasVisibleEmissive() bool`; `Scene.UpdateVisibility` computes it over every list drawn by the shared geometry fragment — visible skyboxes, meshes, skinned meshes and FPS meshes (any index group whose material has `EmissiveTexture != nil`, same lookup shape as `MeshEntity.HasTranslucent`, `meshentity.go:136`). Covering every G-buffer list is what makes the gate lossless by construction.
- **Shadow dirty tracking.** A `shadowClean` bool on `Renderer`. When casters drop to zero: run the existing pass once (it already clears to white and draws nothing), set the flag, skip subsequent frames. When casters return: normal pass, flag cleared. `AllocateBuffers` resets it — re-created targets hold undefined content, so a skipped pass after resize would feed post-processing garbage. The shadow target has no other writer and a constant clear, so no further invalidation is needed.
- **Emissive blur** needs no dirty tracking: the G-buffer pass clears the emissive target to zero every frame, so skipping the blur leaves exactly the cleared zeros (blur-of-zero is zero — visually lossless). Gate: `scene.HasVisibleEmissive()`.
- **Lighting pass and light blur stay unconditional** (Excluded row): no `lightClean` flag.
- Rejected alternatives: per-pass SceneSource count methods (the renderer counts casters from existing lists — one interface addition instead of two); a generic pass-skip table (two passes with different invalidation rules read clearer as explicit gates).

**Phase 2 — material-grouped draw order (root 1 sibling in the geometry pass).** Opaque draws are depth-tested, so order is free:

- **Scene-side**: `addVisible` keeps pushing meshes/skinned entities into the typed `visibleMeshes`/`visibleSkinned` slices but no longer adds them to `s.meshes`/`s.skinnedMeshes` directly; after the entity loop, `UpdateVisibility` sorts each typed slice by its first index group's material name (stable in-place insertion sort — strict-greater comparison keeps equal keys in entity order; string comparison allocates nothing) and then fills `s.meshes`/`s.skinnedMeshes` from them, before `buildTransparent`. FPS list untouched (view models, ≤ 4 entries, layering intent). `buildTransparent` and `updateShadowHeights` (`scene.go:444`, after `UpdateVisibility`) re-sort what they consume by depth/screen size, so the new order only changes their tie order.
- **Load-side**: `assets.copyMeshArrays` sorts the copied `[]rendering.IndexGroup` by material name (stable in-place insertion sort, load-time, once per decoded mesh) before `NewMesh`/`NewSkinnedMesh` create index buffers. This fixes intra-mesh interleaving for every loaded rigid and skinned mesh; built-in shapes (`rendering/shapes.go`, including the skybox cube whose faces are named by index) never pass through it. `EnsureWireframeBuffers` builds per group after this point, so wireframes stay consistent.
- Rejected alternatives: sorting in `bindMeshMaterials` (re-runs on every material load and on `BindMesh`; would reorder the shared skybox cube that `NewSkyboxEntity` renames by group index, scrambling faces on the next arena load); material-pointer sort keys (pointer identity churns across reloads; names are stable); sorting the transparent list (depth order required); sorting per frame with a closure comparator (allocates; GoFront comparator closures allocate).

### 2. Invariants & Safety Bounds

- Zero per-frame allocations: the scene sort is an in-place insertion sort over pre-allocated slices; no slicing, `append`, or comma-ok assertions in the new hot-path code (AGENTS.md zero-alloc rules); `TestRenderFrameDoesNotAllocate` budget unchanged.
- `SceneSource` stays scene-owned lists pulled by the renderer; the renderer remains the only code that knows pass order (docs/architecture.md:126).
- Skipped work must produce exactly the content the full pass would have: shadow → white (no shadow), emissive → zero (no bloom). Any deviation is a behavioural regression.
- `Shapes.SkyBox` group order is index-addressed by `NewSkyboxEntity`; nothing in this plan may reorder index groups after a mesh is created.
- fakegpu records passes, dispatches and `setBindGroup` calls, so every gate is assertable headless; the existing pass-order/pipeline assertions in `rendering_test.go` keep passing for content-present scenes, except `TestRenderPassOrderAndPipelines`: it asserts 3 compute passes with no emissive texture in its scene, so Task 1.2 updates it in the same commit.
- `rendering` stays JavaScript-only; no WASM-side reachability concerns for the new code.

### 3. Edge Cases & Error Handling

- **First frames**: `shadowClean` starts false → the first zero-caster frame runs the (draw-free) clear pass, then skips. No stale content on the very first frame.
- **Resize / `AllocateBuffers`**: `shadowClean` resets; the next frame runs the pass whatever the caster count.
- **Caster with unresolved shadow height**: `CastsShadow()` count stays ≥ 1 → pass runs with zero effective draws, identical to today.
- **Translucent-only emissive material**: `ModeOpaque` skips translucent groups in the G-buffer pass, so it writes no emissive; the scan may still count it (conservative over-count → blur runs, as today).
- **Mesh with nil `Mesh` or empty `Indices`**: sort key is `""`; the entity still draws (Draw no-ops on nil VertexBuffer).
- **Emissive view models / skyboxes**: fps meshes and skyboxes are included in the emissive scan so a glowing view model or emissive sky keeps the blur alive.
- **All SceneSource implementations** must gain `HasVisibleEmissive()`: `scene.Scene`, `rendering_test.go` testScene, `engine_test.go` engineNopScene — the compile gate catches any miss.

---

## Implementation Tasks

### Phase 1: Content-Aware Pass Skipping
- [ ] Task 1.1: Add `HasVisibleEmissive()` to `SceneSource`; `Scene.UpdateVisibility` computes it over visible skybox/mesh/skinned/fps lists; update testScene and engineNopScene
  - Files: `app/src/engine/rendering/drawable.go`, `app/src/engine/scene/drawlists.go`, `app/src/engine/rendering/rendering_test.go`, `app/src/engine/engine_test.go`
  - Test: `app/src/engine/scene/scene_test.go` — failing test: scene with a visible mesh whose material has an `EmissiveTexture` → `HasVisibleEmissive()` true; same for a skinned mesh, an FPS mesh and a skybox; without → false; emissive entity frustum-culled → false
  - Done when: interface compiles across all implementations; scene test passes; flag reflects per-frame visibility, not load-time state
- [ ] Task 1.2: Renderer skip: shadow pass skipped when no `CastsShadow()` caster (one transition pass that clears to white), `shadowClean` reset in `AllocateBuffers`; emissive blur gated on `HasVisibleEmissive()`
  - Files: `app/src/engine/rendering/renderer.go`, `app/src/engine/rendering/renderpasses.go`
  - Test: `app/src/engine/rendering/rendering_test.go` — failing fakegpu tests: (a) zero-caster scene → `shadow` pass on the first frame only, casters present → pass + draws every frame; (b) no-visible-emissive scene → exactly `LightBlurIterations` (+ odd copy-back) `kawase-blur` dispatches, emissive content present → light + `EmissiveIterations` dispatches; (c) `AllocateBuffers` on a zero-caster scene → `shadow` pass runs once more, then skips. Update `TestRenderPassOrderAndPipelines`: its testScene has no emissive texture, so its expected compute passes drop from 3 to 2 (or give it an emissive material to keep 3)
  - Done when: all assertions pass; content-present controls unchanged; `TestRenderFrameDoesNotAllocate` still within budget
- [ ] Task 1.3: Update the `docs/architecture.md` pass table (`shadow` and emissive-blur compute rows) to state the skip conditions
  - Files: `docs/architecture.md`
  - Test: none (docs)
  - Done when: rows match the new behaviour (shadow: skipped after one clearing frame when no visible caster; emissive blur: skipped when no visible surface has an emissive texture); `lighting` row still says it runs every frame; frame-loop prose stays accurate

### Phase 2: Material-Grouped Draw Order
- [ ] Task 2.1: Sort `visibleMeshes`/`visibleSkinned` by first index-group material name (stable in-place insertion sort) and fill the opaque draw lists from them after the entity loop; FPS list untouched; update the `Scene.UpdateVisibility` paragraph in `docs/architecture.md`
  - Files: `app/src/engine/scene/scene.go`, `app/src/engine/scene/drawlists.go`, `docs/architecture.md`
  - Test: `app/src/engine/scene/scene_test.go` — failing tests: entities with interleaved materials → `Meshes()`/`SkinnedMeshes()` group same-material entries contiguously, entity order preserved within a group; transparent list still back-to-front; end-to-end via `setup()` (fakegpu): interleaved insertion order renders with the same `SetBindGroupCalls` as grouped insertion order, identical draw/index/pipeline counts; existing scene heap/zero-alloc tests unchanged
  - Done when: order and churn assertions pass; `buildTransparent`/`updateShadowHeights` behaviour unchanged; zero-alloc preserved; docs paragraph states the grouped order
- [ ] Task 2.2: Sort the index groups by material name in `assets.copyMeshArrays` (stable in-place insertion sort, before GPU buffers are created)
  - Files: `app/src/engine/assets/meshloader.go`
  - Test: `app/src/engine/assets/assets_test.go` — failing test: `copyMeshArrays` (via `BuildMesh` and `BuildSkinnedMesh`) on interleaved group materials [b,a,b] → groups ordered [a,b,b] with their arrays intact and equal names in source order; control: `ResourceManager.BindMesh` on a mesh with unsorted group names leaves its `Indices` order unchanged (skybox cube contract)
  - Done when: both tests pass; wireframe buffers still built per group; existing asset tests pass
