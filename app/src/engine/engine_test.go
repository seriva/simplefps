package engine

import (
	"gofront/dom"
	"strings"
	"testing"
	"time"

	"./mathx"
	"./rendering"
	"./rendering/fakegpu"
	"./systems"
)

// engineNopScene is an empty SceneSource standing in for the game scene.
type engineNopScene struct {
	draw  *rendering.DrawList
	light *rendering.LightList
}

func newEngineNopScene() *engineNopScene {
	return &engineNopScene{draw: rendering.NewDrawList(1), light: rendering.NewLightList(1)}
}

func (s *engineNopScene) Ambient(out *mathx.Vec3) {
	out.X = 0
	out.Y = 0
	out.Z = 0
}
func (s *engineNopScene) Skyboxes() *rendering.DrawList          { return s.draw }
func (s *engineNopScene) Meshes() *rendering.DrawList            { return s.draw }
func (s *engineNopScene) FPSMeshes() *rendering.DrawList         { return s.draw }
func (s *engineNopScene) SkinnedMeshes() *rendering.DrawList     { return s.draw }
func (s *engineNopScene) DirectionalLights() *rendering.DrawList { return s.draw }
func (s *engineNopScene) PointLights() *rendering.LightList      { return s.light }
func (s *engineNopScene) SpotLights() *rendering.LightList       { return s.light }
func (s *engineNopScene) Billboards() *rendering.DrawList        { return s.draw }
func (s *engineNopScene) ParticleEmitters() *rendering.DrawList  { return s.draw }
func (s *engineNopScene) Transparent() *rendering.DrawList       { return s.draw }

// newEngineBackend builds a rendering.Backend driven by the fake GPU device.
func newEngineBackend() (*fakegpu.Device, *rendering.Backend) {
	dev := fakegpu.NewDevice()
	b := rendering.NewBackend()
	b.Canvas = any(map[string]any{"clientWidth": 320, "clientHeight": 240, "width": 320, "height": 240}).(dom.HTMLCanvasElement)
	var d any = dev
	var ctx any = fakegpu.NewContext(dev, 320, 240)
	b.InitWithDevice(d, ctx)
	return dev, b
}

func TestBackendInitFailsWithoutWebGPU(t *testing.T) {
	// Headless Node has no WebGPU, so InitBackend must report ok=false.
	called := false
	InitBackend(func(b *rendering.Backend, ok bool) {
		called = true
		if ok {
			t.Error("Expected InitBackend to fail in headless environment without WebGPU")
		}
		if b != nil {
			t.Error("Expected nil backend on failure")
		}
	})
	if !called {
		t.Fatal("Expected onReady callback to be called")
	}
}

func TestEngineInitGracefulWithoutWebGPU(t *testing.T) {
	e := New()
	ready := false
	e.Init(func() { ready = true })
	if !ready {
		t.Fatal("Expected Init onReady to be called even when WebGPU is unavailable")
	}
}

func TestEngineLifecycle(t *testing.T) {
	dev, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	if e.Backend != b || e.GetBackend() != b {
		t.Fatal("Expected Backend to be set")
	}
	if e.Renderer == nil || !e.Renderer.Ready() {
		t.Fatal("Expected Renderer to be initialized and ready")
	}
	if e.Camera == nil {
		t.Fatal("Expected Camera to be initialized")
	}
	if len(dev.Pipelines) == 0 {
		t.Error("renderer init must create pipelines on the device")
	}

	e.Pause(true)
	if !e.IsPaused() {
		t.Error("Expected engine to be paused")
	}
	e.Pause(false)
	if e.IsPaused() {
		t.Error("Expected engine to be unpaused")
	}

	gameUpdated := false
	alwaysUpdated := false
	e.SetCallbacks(
		func(dt float32) { gameUpdated = true },
		func(dt float32) { alwaysUpdated = true },
	)

	e.FrameStep(1000.0)
	e.FrameStep(1016.0)
	e.Scene = newEngineNopScene()
	dev.ResetFrame()
	e.RenderFrame(1.016)
	e.Scene = nil
	if dev.Submits != 1 {
		t.Errorf("RenderFrame must submit one command buffer, got %d", dev.Submits)
	}

	if !gameUpdated {
		t.Error("Expected gameUpdate callback to be called")
	}
	if !alwaysUpdated {
		t.Error("Expected alwaysUpdate callback to be called")
	}

	// Callbacks receive seconds, capped at MaxFrameTime.
	var gameDt, alwaysDt float32
	e.SetCallbacks(
		func(dt float32) { gameDt = dt },
		func(dt float32) { alwaysDt = dt },
	)
	e.FrameStep(1032.0)
	if gameDt < 0.0159 || gameDt > 0.0161 || alwaysDt != gameDt {
		t.Errorf("expected dt of 0.016 s in both callbacks, got %f / %f", gameDt, alwaysDt)
	}
	e.FrameStep(6032.0)
	if gameDt != MaxFrameTime || alwaysDt != MaxFrameTime {
		t.Errorf("expected dt capped at %f s, got %f / %f", MaxFrameTime, gameDt, alwaysDt)
	}
	e.SetCallbacks(
		func(dt float32) { gameUpdated = true },
		func(dt float32) { alwaysUpdated = true },
	)

	e.Pause(true)
	gameUpdated = false
	alwaysUpdated = false
	e.FrameStep(6048.0)
	if gameUpdated {
		t.Error("Expected gameUpdate NOT to be called when paused")
	}
	if !alwaysUpdated {
		t.Error("Expected alwaysUpdate to be called even when paused")
	}

	e.Dispose()
	if e.Backend != nil {
		t.Error("Expected Backend to be cleaned up after dispose")
	}
	if e.Renderer != nil {
		t.Error("Expected Renderer to be cleaned up after dispose")
	}
}

func TestSettingsSyncToBackend(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	defer e.Dispose()

	s := systems.ActiveSettings
	s.RenderScale = 0.5
	s.DoFSR = true
	e.syncBackendSettings()
	if b.RenderScale != 0.5 || !b.DoFSR {
		t.Errorf("backend settings not synced: scale=%v fsr=%v", b.RenderScale, b.DoFSR)
	}
}

func TestApplySettings(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	defer e.Dispose()

	s := systems.ActiveSettings
	origScale := s.RenderScale
	origFSR := s.DoFSR
	origStats := s.ShowStats
	defer func() {
		s.RenderScale = origScale
		s.DoFSR = origFSR
		s.ShowStats = origStats
		e.ApplySettings()
	}()

	s.RenderScale = 0.5
	s.DoFSR = false
	s.ShowStats = true
	e.ApplySettings()

	if b.RenderScale != 0.5 || b.DoFSR != false {
		t.Errorf("ApplySettings did not sync backend: scale=%v fsr=%v", b.RenderScale, b.DoFSR)
	}
	if !e.Stats.IsVisible() {
		t.Error("ApplySettings did not toggle Stats on")
	}

	s.ShowStats = false
	e.ApplySettings()
	if e.Stats.IsVisible() {
		t.Error("ApplySettings did not toggle Stats off")
	}
}

func TestEngineConsoleCommands(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	defer e.Dispose()
	c := systems.GlobalConsole

	if res := c.ExecuteCmd("settings"); !strings.Contains(res, "\"RenderScale\"") {
		t.Errorf("settings should dump JSON, got %q", res)
	}
	if res := c.ExecuteCmd("sstore"); res != "settings stored" {
		t.Errorf("sstore result %q", res)
	}
	first := c.ExecuteCmd("tnc")
	second := c.ExecuteCmd("tnc")
	if first == second || (first != "noclip on" && first != "noclip off") {
		t.Errorf("tnc should toggle, got %q then %q", first, second)
	}

	d := e.Renderer.Debug
	if c.ExecuteCmd("twf") != "wireframes on" || !d.ShowWireframes {
		t.Error("twf must flip e.Renderer.Debug.ShowWireframes on")
	}
	if c.ExecuteCmd("twf") != "wireframes off" || d.ShowWireframes {
		t.Error("twf must flip e.Renderer.Debug.ShowWireframes off")
	}
	c.ExecuteCmd("tbv")
	c.ExecuteCmd("tlv")
	c.ExecuteCmd("tsk")
	if !d.ShowBoundingVolumes || !d.ShowLightVolumes || !d.ShowSkeleton {
		t.Error("tbv/tlv/tsk must write through to the live debug options")
	}
}

func flipBoolField(p *bool) bool {
	*p = !*p
	return *p
}

// TestToggleDebugFieldPointer guards the pointer-to-field form toggleDebug
// takes (&e.Renderer.Debug.ShowSkeleton). It replaced a per-command flip
// callback that worked around &d.ShowSkeleton being a detached box, a WASM-only
// GoFront bug (engine is a js package). A write through the *bool must reach
// the live options.
func TestToggleDebugFieldPointer(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	defer e.Dispose()

	d := e.Renderer.Debug
	before := d.ShowSkeleton
	if got := flipBoolField(&e.Renderer.Debug.ShowSkeleton); got == before {
		t.Fatalf("flip through *bool returned %v, want %v", got, !before)
	}
	if d.ShowSkeleton == before {
		t.Error("write through &e.Renderer.Debug.ShowSkeleton must reach the live debug options")
	}
	flipBoolField(&d.ShowSkeleton)
	if e.Renderer.Debug.ShowSkeleton != before {
		t.Error("second flip through &d.ShowSkeleton must restore the original value")
	}
}

func TestDebugCommandsWithoutRenderer(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	e.Dispose()

	c := systems.GlobalConsole
	for _, cmd := range []string{"tbv", "twf", "tlv", "tsk"} {
		if res := c.ExecuteCmd(cmd); res != "no renderer" {
			t.Errorf("%s after Dispose returned %q, want %q", cmd, res, "no renderer")
		}
	}
}

func TestStartRequiresScene(t *testing.T) {
	_, b := newEngineBackend()
	e := New()
	e.InitWithBackend(b)
	defer e.Dispose()

	e.Scene = nil
	if err := e.Start(); err != ErrNoScene {
		t.Fatalf("Start without Scene must return ErrNoScene, got %v", err)
	}
	if e.rafId != 0 {
		t.Error("Start must not schedule a frame without a scene")
	}

	e.Scene = newEngineNopScene()
	defer func() { e.Scene = nil }()
	if err := e.Start(); err != nil {
		t.Fatalf("Start with a scene must succeed, got %v", err)
	}
	e.Stop()
}

async func TestEngineReportsDeviceLost(t *testing.T) {
	dev, b := newEngineBackend()
	e := New()
	lost := 0
	e.OnDeviceLost = func() { lost++ }
	e.InitWithBackend(b)
	dev.Lose("unknown", "GPU process crashed")
	await time.Sleep(time.Millisecond) // let the lost promise settle
	if lost != 1 || e.rafId != 0 {
		t.Error("device loss must stop the frame loop and notify OnDeviceLost")
	}
	e.Dispose()
}
