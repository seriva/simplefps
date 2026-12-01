package game

import (
	"gofront/dom"

	"../engine/systems"
)

// GameState represents the current high-level state of the game.
type GameState int

const (
	StateMenu GameState = iota
	StateGame
	StatePaused
)

// StateToString returns the string name for a GameState.
func StateToString(s GameState) string {
	switch s {
	case StateMenu:
		return "MENU"
	case StateGame:
		return "GAME"
	case StatePaused:
		return "PAUSED"
	default:
		return "UNKNOWN"
	}
}

// MenuID names a menu overlay. It is an int so that a string literal cannot
// be passed where a menu is expected.
type MenuID int

const (
	MenuMain MenuID = iota
	MenuSettings
	MenuCredits
	MenuUpdate
)

// StateListener is a callback function invoked on state transitions.
type StateListener func(GameState)

// StateManager orchestrates game state transitions and system notifications.
type StateManager struct {
	State     *gom.Signal[GameState]
	UI        *UIManager
	HUD       *HUD
	Input     *systems.InputManager
	isBlurred bool
	canvasEl  dom.HTMLElement

	CanPause func() bool
	OnPause  func(bool)
}

// NewStateManager creates a new StateManager defaulting to StateMenu.
func NewStateManager() *StateManager {
	return &StateManager{
		State:     gom.NewSignal(StateMenu),
		isBlurred: true,
	}
}

// Current returns the active game state.
func (s *StateManager) Current() GameState {
	return s.State.Get()
}

// AddListener registers a callback invoked on each state change and returns an
// unsubscribe function.
func (s *StateManager) AddListener(fn StateListener) func() {
	return s.State.Subscribe(fn)
}

// CanUseGameplayInput reports whether gameplay input is accepted.
func (s *StateManager) CanUseGameplayInput() bool {
	return s != nil && s.State.Get() == StateGame && !systems.GlobalConsole.IsVisible()
}

// Transition changes the current game state and invokes all listeners.
func (s *StateManager) Transition(next GameState) {
	if s.State.Get() != next {
		isGame := next == StateGame

		// Orchestrate systems
		if s.Input != nil {
			s.Input.ToggleCursor(!isGame)
			s.Input.ToggleVirtualInput(isGame)
		}
		s.SetBlurred(!isGame)

		if s.OnPause != nil {
			if isGame {
				s.OnPause(false)
			} else if s.CanPause == nil || s.CanPause() {
				s.OnPause(true)
			}
		}

		if s.HUD != nil {
			s.HUD.Toggle(isGame)
		}

		s.State.Set(next)
	}
}

// EnterMenu transitions to StateMenu and requests the menu overlay to show.
func (s *StateManager) EnterMenu(menu MenuID) {
	s.Transition(StateMenu)
	if s.UI != nil {
		s.UI.Show(menu)
	}
}

// EnterGame transitions to StateGame and hides menu overlays.
func (s *StateManager) EnterGame() {
	s.Transition(StateGame)
	if s.UI != nil {
		s.UI.Hide()
	}
}

// Pause transitions to StatePaused.
func (s *StateManager) Pause() {
	s.Transition(StatePaused)
}

// Resume transitions back to StateGame.
func (s *StateManager) Resume() {
	s.Transition(StateGame)
}

// IsBlurred returns whether the rendering canvas is currently blurred.
func (s *StateManager) IsBlurred() bool {
	return s.isBlurred
}

// SetBlurred sets the canvas blur state and updates canvas style if available.
func (s *StateManager) SetBlurred(blurred bool) {
	s.isBlurred = blurred
	canvas := s.getCanvas()
	if canvas != nil {
		if blurred {
			canvas.style.setProperty("filter", "blur(8px)")
		} else {
			canvas.style.setProperty("filter", "blur(0px)")
		}
	}
}

func (s *StateManager) getCanvas() dom.HTMLElement {
	if s.canvasEl == nil && document != nil {
		el := document.querySelector("canvas")
		if el != nil {
			s.canvasEl = el.(dom.HTMLElement)
			s.canvasEl.style.setProperty("transition", "filter 25ms linear")
			if s.isBlurred {
				s.canvasEl.style.setProperty("filter", "blur(8px)")
			} else {
				s.canvasEl.style.setProperty("filter", "blur(0px)")
			}
		}
	}
	return s.canvasEl
}
