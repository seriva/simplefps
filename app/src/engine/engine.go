package engine

import (
	"errors"
	"gofront/dom"
	"strconv"

	"./assets"
	"./physics"
	"./rendering"
	"./systems"
)

// ErrNoScene is returned by Start when Scene is unset.
var ErrNoScene = errors.New("engine: Start called without a Scene")

const noRenderer = "no renderer"

// Engine owns the rendering backend, renderer, camera, input, stats overlay,
// resource manager, and main animation loop.
type Engine struct {
	Camera    *systems.Camera
	Renderer  *rendering.Renderer
	Backend   *rendering.Backend
	Input     *systems.InputManager
	Stats     *systems.StatsOverlay
	Resources *assets.ResourceManager

	// Scene is the SceneSource rendered each frame. Game code sets it
	// before Start; the renderer never runs without one.
	Scene rendering.SceneSource

	// DirtTexture is the lens-dirt overlay handed to the post-processing pass.
	DirtTexture *rendering.Texture

	// OnDeviceLost fires once if the GPU device is lost while running; the
	// frame loop is already stopped. Recovery means reloading the page.
	OnDeviceLost func()

	// Both callbacks receive the frame time in seconds.
	gameUpdate   func(dt float32)
	alwaysUpdate func(dt float32)
	paused       bool
	initialized  bool

	lastTime float64
	rafId    int

	resizeListener func(dom.Event)

	// renderOptions is refilled from ActiveSettings once per frame by
	// RenderFrame; it is the only path settings take into the renderer.
	renderOptions *rendering.RenderOptions
	cameraView    *rendering.CameraView

	lastAppliedRenderScale float32
	lastAppliedDoFSR       bool
	lastAppliedCanvasW     int
	lastAppliedCanvasH     int
}

// New creates an uninitialised Engine with fresh Input, Stats, and Resources.
func New() *Engine {
	return &Engine{
		Input:         systems.NewInputManager(),
		Stats:         systems.NewStatsOverlay(),
		Resources:     assets.NewResourceManager(),
		renderOptions: &rendering.RenderOptions{},
		cameraView:    &rendering.CameraView{},
	}
}

// InitBackend initialises the WebGPU backend, reporting whether initialisation succeeded.
func InitBackend(onReady func(backend *rendering.Backend, ok bool)) {
	if navigator == nil || navigator.gpu == nil {
		if onReady != nil {
			onReady(nil, false)
		}
		return
	}
	gpuBackend := rendering.NewBackend()
	gpuBackend.Init(func(ok bool) {
		if onReady != nil {
			onReady(gpuBackend, ok)
		}
	})
}

// Resize updates viewport dimensions on backend, camera, and renderer.
func (e *Engine) Resize() {
	if !e.initialized || e.Backend == nil {
		return
	}
	e.syncBackendSettings()
	e.lastAppliedRenderScale = systems.ActiveSettings.RenderScale
	e.lastAppliedDoFSR = systems.ActiveSettings.DoFSR
	e.lastAppliedCanvasW = e.Backend.GetNativeWidth()
	e.lastAppliedCanvasH = e.Backend.GetNativeHeight()
	e.Backend.Resize()
	if e.Camera != nil {
		e.Camera.UpdateProjection(e.Backend.GetAspectRatio())
	}
	if e.Renderer != nil {
		e.Renderer.Resize(e.Backend.GetWidth(), e.Backend.GetHeight(), systems.ActiveSettings.DoFSR)
	}
}

// ApplySettings synchronizes live settings across engine systems, backend, and renderer.
func (e *Engine) ApplySettings() {
	if !e.initialized {
		return
	}
	if e.Stats != nil && e.Stats.IsVisible() != systems.ActiveSettings.ShowStats {
		e.Stats.Toggle(systems.ActiveSettings.ShowStats)
	}
	if e.Backend != nil {
		w := e.Backend.GetNativeWidth()
		h := e.Backend.GetNativeHeight()
		s := systems.ActiveSettings
		if s.RenderScale != e.lastAppliedRenderScale || s.DoFSR != e.lastAppliedDoFSR || w != e.lastAppliedCanvasW || h != e.lastAppliedCanvasH {
			e.Resize()
		}
	}
}

// Init initialises the GPU backend, then sets up pipelines, geometry
// primitives, camera, and renderer. onReady fires once initialisation finishes.
func (e *Engine) Init(onReady func()) {
	InitBackend(func(backend *rendering.Backend, ok bool) {
		if !ok || backend == nil {
			if systems.GlobalConsole != nil {
				systems.GlobalConsole.Error("Failed to initialize WebGPU")
			}
			if onReady != nil {
				onReady()
			}
			return
		}
		e.InitWithBackend(backend)
		if onReady != nil {
			onReady()
		}
	})
}

// InitWithBackend sets up the engine with a pre-created, ready Backend.
func (e *Engine) InitWithBackend(backend *rendering.Backend) {
	e.Backend = backend
	backend.OnLost(e.deviceLost)
	e.syncBackendSettings()

	e.Camera = systems.NewCamera()

	e.Renderer = rendering.NewRenderer(e.Backend)
	e.Renderer.Init(e.Backend.GetWidth(), e.Backend.GetHeight(), systems.ActiveSettings.DoFSR)
	e.initialized = true

	if window != nil && window.addEventListener != nil && e.resizeListener == nil {
		e.resizeListener = func(evt dom.Event) { e.Resize() }
		window.addEventListener("resize", e.resizeListener)
	}
	systems.GlobalConsole.RegisterCmd("rscale", e.rscaleCmd)
	systems.GlobalConsole.RegisterCmd("stats", e.statsCmd)
	systems.GlobalConsole.RegisterCmd("settings", settingsCmd)
	systems.GlobalConsole.RegisterCmd("sstore", sstoreCmd)
	systems.GlobalConsole.RegisterCmd("tnc", tncCmd)
	e.RegisterDebugCommands()
	e.Stats.Mount()
	if systems.ActiveSettings.ShowStats {
		e.Stats.Toggle(true)
	}

	e.Resize()
}

// deviceLost stops the frame loop and hands the failure to OnDeviceLost.
func (e *Engine) deviceLost(reason, message string) {
	e.Stop()
	systems.GlobalConsole.Error("GPU device lost (" + reason + "): " + message)
	if e.OnDeviceLost != nil {
		e.OnDeviceLost()
	}
}

// statsCmd toggles the debug stats overlay.
func (e *Engine) statsCmd(args []string) string {
	show := !e.Stats.IsVisible()
	systems.ActiveSettings.ShowStats = show
	systems.ActiveSettings.Save()
	if e.Stats.Toggle(show) {
		return "stats on"
	}
	return "stats off"
}

// settingsCmd dumps the active settings as JSON.
func settingsCmd(args []string) string {
	return systems.ActiveSettings.ToJSON()
}

// sstoreCmd persists the active settings to localStorage.
func sstoreCmd(args []string) string {
	systems.ActiveSettings.Save()
	return "settings stored"
}

// tncCmd toggles noclip on the FPS controller.
func tncCmd(args []string) string {
	if physics.ToggleNoclip() {
		return "noclip on"
	}
	return "noclip off"
}

// RegisterDebugCommands registers the debug overlay toggles (tbv, twf, tlv,
// tsk) on the global console. They flip e.Renderer.Debug at call time.
func (e *Engine) RegisterDebugCommands() {
	c := systems.GlobalConsole
	c.RegisterCmd("tbv", func(args []string) string {
		if e.Renderer == nil {
			return noRenderer
		}
		return toggleDebug("bounding volumes", &e.Renderer.Debug.ShowBoundingVolumes)
	})
	c.RegisterCmd("twf", func(args []string) string {
		if e.Renderer == nil {
			return noRenderer
		}
		return toggleDebug("wireframes", &e.Renderer.Debug.ShowWireframes)
	})
	c.RegisterCmd("tlv", func(args []string) string {
		if e.Renderer == nil {
			return noRenderer
		}
		return toggleDebug("light volumes", &e.Renderer.Debug.ShowLightVolumes)
	})
	c.RegisterCmd("tsk", func(args []string) string {
		if e.Renderer == nil {
			return noRenderer
		}
		return toggleDebug("skeleton", &e.Renderer.Debug.ShowSkeleton)
	})
}

// toggleDebug flips the live debug option behind flag and reports the new state.
// Callers check e.Renderer first: taking &e.Renderer.Debug.X needs it.
func toggleDebug(name string, flag *bool) string {
	*flag = !*flag
	if *flag {
		return name + " on"
	}
	return name + " off"
}

// rscaleCmd sets the render scale (0.2..1) and reallocates render targets.
func (e *Engine) rscaleCmd(args []string) string {
	if len(args) == 0 {
		return "rscale " + strconv.FormatFloat(float64(systems.ActiveSettings.RenderScale), 'f', 2, 32)
	}
	v, err := strconv.ParseFloat(args[0], 32)
	if err != nil {
		return "usage: rscale <0.2..1>"
	}
	if v < 0.2 {
		v = 0.2
	}
	if v > 1.0 {
		v = 1.0
	}
	systems.ActiveSettings.RenderScale = float32(v)
	systems.ActiveSettings.Save()
	e.ApplySettings()
	return "rscale set to " + strconv.FormatFloat(v, 'f', 2, 32)
}

// syncBackendSettings pushes RenderScale/DoFSR from Settings into the backend.
func (e *Engine) syncBackendSettings() {
	s := systems.ActiveSettings
	if e.Backend != nil {
		e.Backend.RenderScale = s.RenderScale
		e.Backend.DoFSR = s.DoFSR
	}
}

// Pause pauses or unpauses gameplay simulation.
func (e *Engine) Pause(p bool) {
	e.paused = p
}

// IsPaused returns whether gameplay simulation is currently paused.
func (e *Engine) IsPaused() bool {
	return e.paused
}

// MaxFrameTime caps the frame time (seconds) handed to the update callbacks,
// so a stalled tab does not simulate one huge step.
const MaxFrameTime = float32(0.1)

// SetCallbacks registers the game tick and always-update (multiplayer)
// callbacks; both receive the frame time in seconds.
func (e *Engine) SetCallbacks(update func(dt float32), always func(dt float32)) {
	e.gameUpdate = update
	e.alwaysUpdate = always
}

// FrameStep executes a single tick of input, callbacks, and camera updates.
// now is the frame timestamp in milliseconds (performance.now); the callbacks
// receive the elapsed time in seconds, capped at MaxFrameTime.
func (e *Engine) FrameStep(now float64) {
	if e.lastTime == 0.0 {
		e.lastTime = now
	}
	dt := min(float32((now-e.lastTime)*0.001), MaxFrameTime)
	e.lastTime = now

	e.Input.Update()

	if e.alwaysUpdate != nil {
		e.alwaysUpdate(dt)
	}
	if !e.paused && e.gameUpdate != nil {
		// The game tick refreshes the camera itself before culling.
		e.gameUpdate(dt)
	} else if e.Camera != nil {
		e.Camera.Update()
	}
}

// syncRenderOptions copies the live Settings into the per-frame RenderOptions.
func (e *Engine) syncRenderOptions() {
	s := systems.ActiveSettings
	e.renderOptions.ProceduralDetail = s.ProceduralDetail
	e.renderOptions.LightBlurIterations = s.LightBlurIterations
	e.renderOptions.EmissiveIterations = s.EmissiveIteration
	e.renderOptions.EmissiveOffset = s.EmissiveOffset
	e.renderOptions.EmissiveMult = s.EmissiveMult
	e.renderOptions.Gamma = s.Gamma
	e.renderOptions.DoDirt = s.DoDirt
	e.renderOptions.DirtIntensity = s.DirtIntensity
	e.renderOptions.ShadowIntensity = s.ShadowIntensity
	e.renderOptions.DoFSR = s.DoFSR
	e.renderOptions.FsrSharpness = s.FsrSharpness
	e.renderOptions.Dirt = e.DirtTexture
}

// RenderFrame renders one frame with the active camera, scene and settings.
func (e *Engine) RenderFrame(timeSeconds float32) {
	if e.Renderer == nil || e.Camera == nil || e.Scene == nil {
		return
	}
	e.cameraView.Position = e.Camera.Position
	e.cameraView.View = e.Camera.View
	e.cameraView.Projection = e.Camera.Projection
	e.cameraView.ViewProjection = e.Camera.ViewProjection
	e.cameraView.InverseViewProjection = e.Camera.InverseViewProjection
	e.syncRenderOptions()
	e.Renderer.Render(e.cameraView, e.Scene, e.renderOptions, timeSeconds)
	rs := e.Renderer.Stats
	e.Stats.SetRenderStats(rs.MeshCount, rs.LightCount, rs.TriangleCount)
}

// frameLoop is the animation frame callback.
func (e *Engine) frameLoop() {
	if !e.initialized {
		return
	}
	var now float64
	if performance != nil && performance.now != nil {
		now = performance.now()
	}
	e.FrameStep(now)
	e.RenderFrame(float32(now * 0.001))
	if e.Camera != nil {
		e.Stats.Update(now, &e.Camera.Position)
	}
	if e.rafId != 0 && window != nil && window.requestAnimationFrame != nil {
		e.rafId = window.requestAnimationFrame(e.frameLoop)
	}
}

// Start begins the requestAnimationFrame loop. It fails with ErrNoScene
// (also logged to the console) when no Scene has been installed.
func (e *Engine) Start() error {
	if e.Scene == nil {
		systems.GlobalConsole.Error(ErrNoScene.Error())
		return ErrNoScene
	}
	if e.rafId == 0 && window != nil && window.requestAnimationFrame != nil {
		e.Input.ResetDelta()
		e.lastTime = 0
		e.rafId = window.requestAnimationFrame(e.frameLoop)
	}
	return nil
}

// Stop pauses the requestAnimationFrame loop.
func (e *Engine) Stop() {
	if e.rafId != 0 && window != nil && window.cancelAnimationFrame != nil {
		window.cancelAnimationFrame(e.rafId)
		e.rafId = 0
	}
}

// GetCanvas returns the active rendering canvas.
func (e *Engine) GetCanvas() dom.HTMLCanvasElement {
	if e.Backend == nil {
		return nil
	}
	return e.Backend.GetCanvas()
}

// GetAspectRatio returns the canvas aspect ratio.
func (e *Engine) GetAspectRatio() float32 {
	if e.Backend == nil {
		return 1.0
	}
	return e.Backend.GetAspectRatio()
}

// GetBackend returns the active GPU render backend.
func (e *Engine) GetBackend() *rendering.Backend {
	return e.Backend
}

// Dispose releases engine resources and halts the frame loop.
func (e *Engine) Dispose() {
	e.Stop()
	if e.resizeListener != nil && window != nil && window.removeEventListener != nil {
		window.removeEventListener("resize", e.resizeListener)
	}
	e.resizeListener = nil
	e.Input.Dispose()
	if e.Renderer != nil {
		e.Renderer.Dispose()
		e.Renderer = nil
	}
	if e.Backend != nil {
		e.Backend.Dispose()
		e.Backend = nil
	}
	e.initialized = false
	e.lastAppliedRenderScale = 0
	e.lastAppliedDoFSR = false
	e.lastAppliedCanvasW = 0
	e.lastAppliedCanvasH = 0
}
