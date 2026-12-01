package systems

import (
	"encoding/json"
	"gofront/dom"
	"regexp"
)

const settingsStorageKey = "settings"

// EngineSettings configures graphics, audio, display, and key bindings.
// Field names are the localStorage JSON keys; keep them stable.
type EngineSettings struct {
	IsMobile             bool    `json:"IsMobile"`
	ZNear                float32 `json:"ZNear"`
	ZFar                 float32 `json:"ZFar"`
	RenderScale          float32 `json:"RenderScale"`
	AnisotropicFiltering int     `json:"AnisotropicFiltering"`
	Gamma                float32 `json:"Gamma"`
	DoFSR                bool    `json:"DoFSR"`
	FsrSharpness         float32 `json:"FsrSharpness"`
	ProceduralDetail     bool    `json:"ProceduralDetail"`
	EmissiveOffset       float32 `json:"EmissiveOffset"`
	EmissiveMult         float32 `json:"EmissiveMult"`
	EmissiveIteration    int     `json:"EmissiveIteration"`
	ShowStats            bool    `json:"ShowStats"`
	ShadowIntensity      float32 `json:"ShadowIntensity"`
	LightBlurIterations  int     `json:"LightBlurIterations"`
	DoDirt               bool    `json:"DoDirt"`
	DirtIntensity        float32 `json:"DirtIntensity"`

	// Controls (keyCodes)
	Forward         int     `json:"Forward"`
	Backwards       int     `json:"Backwards"`
	Left            int     `json:"Left"`
	Right           int     `json:"Right"`
	Jump            int     `json:"Jump"`
	LookSensitivity float32 `json:"LookSensitivity"`
}

// NewDefaultSettings creates an EngineSettings configured with default values.
func NewDefaultSettings(isMobile bool) *EngineSettings {
	renderScale := float32(1.0)
	if isMobile {
		renderScale = 0.5
	}
	return &EngineSettings{
		IsMobile:             isMobile,
		ZNear:                0.1,
		ZFar:                 8192.0,
		RenderScale:          renderScale,
		AnisotropicFiltering: 16,
		Gamma:                1.0,
		DoFSR:                !isMobile,
		FsrSharpness:         0.2,
		ProceduralDetail:     true,
		EmissiveOffset:       1.35,
		EmissiveMult:         1.75,
		EmissiveIteration:    6,
		ShowStats:            false,
		ShadowIntensity:      0.5,
		LightBlurIterations:  4,
		DoDirt:               true,
		DirtIntensity:        0.25,

		Forward:         87, // 'W'
		Backwards:       83, // 'S'
		Left:            65, // 'A'
		Right:           68, // 'D'
		Jump:            32, // Space
		LookSensitivity: 0.25,
	}
}

var _mobileUA = regexp.MustCompile(`(?i)Mobi|Android`)

// DetectMobile reports whether the current browser is a mobile device.
// Returns false outside a browser (tests, SSR).
func DetectMobile() bool {
	if window == nil {
		return false
	}
	nav := window.navigator
	if nav == nil {
		return false
	}
	if nav.userAgentData != nil {
		return nav.userAgentData.mobile == true
	}
	if window.matchMedia != nil && window.matchMedia("(max-width: 768px)").matches == true {
		return true
	}
	return _mobileUA.MatchString(nav.userAgent)
}

// storage returns window.localStorage or nil when unavailable.
func storage() dom.Storage {
	if window == nil {
		return nil
	}
	return window.localStorage
}

// ApplyJSON merges a stored JSON object over the current values; unknown keys are
// ignored by consumers and missing keys keep their defaults. IsMobile is never
// taken from storage.
func (s *EngineSettings) ApplyJSON(stored string) error {
	isMobile := s.IsMobile
	err := json.Unmarshal([]byte(stored), s)
	s.IsMobile = isMobile
	return err
}

// ToJSON serialises the settings for storage.
func (s *EngineSettings) ToJSON() string {
	b, err := json.Marshal(s)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// Load merges stored settings over the defaults, or persists the defaults if
// nothing is stored yet. No-op outside a browser.
func (s *EngineSettings) Load() {
	st := storage()
	if st == nil {
		return
	}
	stored := st.getItem(settingsStorageKey)
	if stored != nil {
		console.log("[Settings] Using stored settings")
		if err := s.ApplyJSON(stored); err != nil {
			console.warn("[Settings] Failed to parse stored settings, keeping defaults:", err)
		}
		return
	}
	console.log("[Settings] Using default settings")
	s.Save()
}

// Save persists the settings to localStorage. No-op outside a browser.
func (s *EngineSettings) Save() {
	st := storage()
	if st == nil {
		return
	}
	st.setItem(settingsStorageKey, s.ToJSON())
}

// ActiveSettings is the singleton configuration used across all engine subsystems.
var ActiveSettings = NewDefaultSettings(DetectMobile())
