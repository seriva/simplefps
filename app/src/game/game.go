package game

import (
	"../engine"
	"../engine/mathx"
	"../engine/physics"
	"../engine/scene"
	"../engine/systems"
)

// Fixed-step simulation (game.js).
const (
	FixedDT  = float32(1.0 / 120.0)
	MaxAccum = float32(0.1) // matches the engine's 100ms frame cap
)

// Game ties the gameplay systems together: arena, player controller,
// weapons, projectiles and pickups, driven by a fixed-step update loop.
type Game struct {
	Engine      *engine.Engine
	Scene       *scene.Scene
	Camera      *systems.Camera
	State       *StateManager
	HUD         *HUD
	Loading     *LoadingManager
	Player      *PlayerState
	Projectiles *ProjectileSystem
	Weapons     *WeaponSystem
	Pickups     *PickupSystem
	Arena       *Arena
	Controls    *Controls
	Controller  *physics.FPSController
	Multiplayer *Multiplayer

	accum float32

	// JS-side copy of the WASM controller position for this frame.
	playerPos mathx.Vec3
}

// NewGame builds the gameplay systems around an engine, scene, and camera.
// When eng or state is nil, isolated instances are created.
func NewGame(eng *engine.Engine, s *scene.Scene, camera *systems.Camera, state *StateManager, hud *HUD, loading *LoadingManager) *Game {
	if eng == nil {
		eng = engine.New()
	}
	if state == nil {
		state = NewStateManager()
	}
	g := &Game{
		Engine:  eng,
		Scene:   s,
		Camera:  camera,
		State:   state,
		HUD:     hud,
		Loading: loading,
		Player:  NewPlayerState(),
	}
	g.Projectiles = NewProjectileSystem(s, camera)
	g.Projectiles.Resources = eng.Resources
	g.Weapons = NewWeaponSystem(s, camera, g.Projectiles)
	g.Weapons.Resources = eng.Resources
	g.Weapons.GetAspectRatio = eng.GetAspectRatio
	g.Pickups = NewPickupSystem(g.Player)
	g.Pickups.Resources = eng.Resources
	g.Arena = NewArena(s, camera, g.Pickups)
	g.Arena.Resources = eng.Resources
	g.Controls = NewControls(g.Weapons, g.State, eng.Input)
	g.Controls.OnJump = g.Jump
	g.Multiplayer = NewMultiplayer(s, camera)
	g.Multiplayer.Resources = eng.Resources

	g.Pickups.OnWeaponCollected = func(pickupType string) {
		if idx := WeaponIndexByType(pickupType); idx >= 0 {
			g.Weapons.Unlock(idx)
		}
	}
	g.Pickups.IsWeaponUnlocked = func(idx int) bool {
		return g.Weapons.IsUnlocked(idx)
	}
	if g.HUD != nil {
		g.Player.OnChange = func(health, armor, ammo int) {
			g.HUD.Update(health, armor, ammo)
		}
		g.HUD.Update(g.Player.Health, g.Player.Armor, g.Player.Ammo)
	}
	if g.Loading != nil {
		g.Arena.OnLoadStart = func() { g.Loading.Toggle(true) }
		g.Arena.OnLoadEnd = func() { g.Loading.Toggle(false) }
	}
	g.State.CanPause = func() bool {
		return g.Multiplayer == nil || !g.Multiplayer.IsConnected()
	}
	return g
}

// Init installs the scene as the render source and binds the controller (if
// already spawned).
func (g *Game) Init() {
	g.bindController()
	g.Engine.Scene = g.Scene
	g.Multiplayer.Init()
}

// bindController points the FPS controller at the scene's static world for
// raycasts. The camera pose is copied in and out each frame (see Update).
func (g *Game) bindController() {
	if g.Controller == nil {
		return
	}
	if g.Scene != nil {
		g.Controller.Provider = g.Scene.StaticWorld()
	}
}

// syncCameraIn copies the camera pose into the (WASM-owned) controller pose.
// Field-wise live-view writes stay allocation-free; a single multi-float call
// into WASM makes V8 box each non-integer argument.
func (g *Game) syncCameraIn() {
	pose := &g.Controller.Camera
	pose.Position.Copy(&g.Camera.Position)
	pose.Direction.Copy(&g.Camera.Direction)
	pose.Up.Copy(&g.Camera.UpVector)
}

// syncCameraOut copies the pose SyncCamera / noclip produced back to the camera.
func (g *Game) syncCameraOut() {
	pose := &g.Controller.Camera
	g.Camera.Position.Copy(&pose.Position)
	g.Camera.UpVector.Copy(&pose.Up)
}

// Dispose tears down networking and state callbacks.
func (g *Game) Dispose() {
	g.Multiplayer.Disconnect()
	if g.State != nil && g.State.CanPause != nil {
		g.State.CanPause = nil
	}
}

// Jump makes the player jump when gameplay input is allowed.
func (g *Game) Jump() {
	if !g.State.CanUseGameplayInput() || g.Controller == nil {
		return
	}
	g.Controller.Jump()
}

// Load loads the arena and spawns the player, weapons and pickups.
async func (g *Game) Load(mapName string) bool {
	g.accum = 0
	ok := await g.Arena.Load(mapName)
	if !ok {
		return false
	}
	g.SpawnPlayer()
	return true
}

// SpawnPlayer (re)creates the controller at the arena spawn point and resets
// the gameplay systems. Split from Load so tests can drive it synchronously.
func (g *Game) SpawnPlayer() {
	spawn := g.Arena.SpawnPoint
	if spawn == nil {
		spawn = &SpawnPoint{}
	}

	g.Controller = physics.NewFPSController(&spawn.Position, &physics.FPSControllerConfig{
		OnLand: func() { g.Weapons.OnLand() },
		OnJump: func() { g.Weapons.OnJump() },
	})
	g.bindController()

	if g.Camera != nil {
		g.Camera.SetRotation(0, ToDegree(spawn.Rotation.Y), 0)
	}

	g.Weapons.Load()
	g.Player.Reset()
	g.Weapons.Reset()
	g.Projectiles.Reset()
}

// Update is the per-frame gameplay tick (frameTime in ms): look, movement
// input, fixed-step physics, camera sync, pickups and scene update. It owns
// the per-frame Camera.Update (the engine skips its own while the tick runs).
// Multiplayer is ticked separately via engine.SetCallbacks' always-update so
// networking continues while the engine is paused.
func (g *Game) Update(frameTime float32) {
	if g.Engine.IsPaused() {
		return
	}

	if !g.State.CanUseGameplayInput() {
		g.accum = 0
		if g.Camera != nil {
			g.Camera.Update()
		}
		if g.Multiplayer != nil && g.Multiplayer.IsConnected() {
			if g.Scene != nil {
				g.Scene.Update(frameTime)
			}
		}
		return
	}

	ft := frameTime / 1000
	input := g.Engine.Input
	settings := systems.ActiveSettings

	if g.Camera != nil {
		cursor := input.CursorMovement()
		g.Camera.AddRotation(cursor.Y*settings.LookSensitivity, -cursor.X*settings.LookSensitivity)
	}

	var strafe, move float32
	if input.IsDown(settings.Forward) {
		move += 1
	}
	if input.IsDown(settings.Backwards) {
		move -= 1
	}
	if input.IsDown(settings.Left) {
		strafe -= 1
	}
	if input.IsDown(settings.Right) {
		strafe += 1
	}

	g.Weapons.SetIsMoving(move != 0 || strafe != 0)
	if g.Controller != nil {
		g.Weapons.SetIsGrounded(g.Controller.IsGrounded())
		if g.Camera != nil {
			g.syncCameraIn()
		}
	}

	g.accum += ft
	if g.accum > MaxAccum {
		g.accum = MaxAccum
	}
	for g.accum >= FixedDT {
		if g.Controller != nil {
			g.Controller.Update(FixedDT)
			g.Controller.MoveWithCamera(strafe, move, FixedDT)
		}
		g.Projectiles.Update(FixedDT)
		g.accum -= FixedDT
	}

	if g.Controller != nil {
		g.Controller.SyncCamera(ft)
		if g.Camera != nil {
			g.syncCameraOut()
		}
		g.playerPos.Copy(&g.Controller.Position)
		g.Pickups.Update(&g.playerPos)
	}

	// Refresh view/frustum now so scene culling sees this frame's camera pose
	// instead of last frame's.
	if g.Camera != nil {
		g.Camera.Update()
	}

	if g.Scene != nil {
		g.Scene.Update(frameTime)
	}
}
