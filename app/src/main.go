package main

import (
	"time"

	"./engine"
	"./engine/systems"
	"./game"
	"js:./interop.d.ts"
)

// coreResources is loaded before the arena so shared assets (dirt overlay,
// skybox, weapons, pickups, sounds) are resident for every map.
var coreResources = []string{"resources.list"}

// initEngine wraps the callback-based eng.Init in a Promise.
func initEngine(eng *engine.Engine) any {
	return Reflect.construct(Promise, []any{func(resolve func(any), reject any) {
		eng.Init(func() { resolve(nil) })
	}})
}

// reloadPage restarts the app; the only recovery from a fatal boot or GPU error.
func reloadPage() {
	if window != nil && window.location != nil {
		window.location.reload()
	}
}

// showFatal leaves gameplay (releasing pointer lock), hides the loading
// screen and offers a reload.
func showFatal(app *game.App, titleKey, messageKey string) {
	if app.State.Current() == game.StateGame {
		app.State.Pause()
	}
	app.Loading.Toggle(false)
	app.UI.ShowDialog(game.Translate(titleKey), game.Translate(messageKey), reloadPage, nil)
}

async func boot() any {
	systems.ActiveSettings.Load()
	systems.GlobalConsole.Mount()

	eng := engine.New()
	app := game.NewApp(eng)
	app.UI.OnSettingsChanged = func() {
		eng.ApplySettings()
	}
	app.Mount(systems.ActiveSettings.IsMobile)
	app.Loading.Toggle(true)

	await initEngine(eng)
	if eng.GetBackend() == nil {
		// eng.Init already logged the failure; stop before touching GPU resources.
		showFatal(app, "RENDERER", "WEBGPU_REQUIRED")
		return nil
	}
	eng.OnDeviceLost = func() { showFatal(app, "RENDERER", "GPU_LOST") }
	eng.Input.Attach()

	eng.Resources.Init(eng.GetBackend())
	await eng.Resources.Load(coreResources)
	eng.DirtTexture = eng.Resources.GetTexture("system/dirt.webp")

	g := app.NewDefaultGame()
	ok := await g.Load("demo")
	if !ok {
		systems.GlobalConsole.Error("Critical Game Initialization Failure: arena failed to load")
		showFatal(app, "ERROR", "LOAD_FAILED")
		return nil
	}
	// Networking keeps ticking while the engine is paused.
	eng.SetCallbacks(
		func(dt float32) { g.Update(dt) },
		func(dt float32) { g.Multiplayer.Update(dt) },
	)

	g.Controls.Init()
	g.Init()
	app.Update.Init()

	// Render one frame behind the blur before revealing the menu.
	app.State.EnterGame()
	if err := eng.Start(); err != nil {
		showFatal(app, "ERROR", "LOAD_FAILED")
		return nil
	}
	await time.Sleep(100 * time.Millisecond)
	app.Loading.Toggle(false)
	app.State.EnterMenu(game.MenuMain)
	return nil
}

func main() {
	boot().catch(func(err any) {
		console.error("Critical Game Initialization Failure:", err)
	})
}
