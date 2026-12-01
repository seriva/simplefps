package game

import (
	"../engine"
	"../engine/scene"
	"../engine/systems"
)

// App owns the top-level game shell (state, overlays, HUD, loading, updates)
// and wires their collaborators against an Engine without package-level singletons.
type App struct {
	Engine  *engine.Engine
	State   *StateManager
	UI      *UIManager
	HUD     *HUD
	Loading *LoadingManager
	Update  *UpdateManager
}

// NewApp creates and wires the game shell components around eng.
func NewApp(eng *engine.Engine) *App {
	if eng == nil {
		eng = engine.New()
	}
	state := NewStateManager()
	ui := NewUIManager()
	hud := NewHUD()
	loading := NewLoadingManager()
	update := NewUpdateManager(state, loading)

	state.UI = ui
	state.HUD = hud
	state.Input = eng.Input
	state.OnPause = eng.Pause
	ui.State = state
	ui.OnVersionCheck = update.Force
	ui.OnUpdateYes = update.Update
	hud.OnMenu = func() { state.EnterMenu(MenuMain) }

	return &App{
		Engine:  eng,
		State:   state,
		UI:      ui,
		HUD:     hud,
		Loading: loading,
		Update:  update,
	}
}

// Mount attaches the menu, HUD, and loading overlays to the document.
func (a *App) Mount(isMobile bool) {
	a.UI.Mount()
	a.HUD.Mount(isMobile)
	a.Loading.Mount()
}

// NewDefaultGame creates a Game around the engine's active camera and a new
// scene, wiring the resource loader to the app's loading screen.
func (a *App) NewDefaultGame() *Game {
	camera := a.Engine.Camera
	if camera == nil {
		camera = systems.NewCamera()
	}
	s := scene.NewScene(camera)
	a.Engine.Resources.OnLoadStart = func() { a.Loading.Toggle(true) }
	a.Engine.Resources.OnLoadEnd = func() { a.Loading.Toggle(false) }
	g := NewGame(a.Engine, s, camera, a.State, a.HUD, a.Loading)
	if a.Engine.Renderer != nil {
		g.Arena.SkyboxMesh = a.Engine.Renderer.Shapes.SkyBox
	}
	return g
}
