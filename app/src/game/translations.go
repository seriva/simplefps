package game

const defaultLanguage = "en-US"

var translations = map[string]map[string]string{
	"en-US": {
		"YES":               "Yes",
		"NO":                "No",
		"START_GAME":        "Start game",
		"CONTINUE_GAME":     "Continue game",
		"MAIN_MENU":         "Main Menu",
		"VERSION_CHECK":     "Check for updates",
		"VERSION_NEW":       "A new version is available. Do you want to update now?",
		"SETTINGS":          "Settings",
		"BACK":              "Back",
		"RENDER_SCALE":      "Render Scale",
		"GAMMA":             "Gamma",
		"FSR":               "FSR",
		"FSR_SHARPNESS":     "FSR Sharpness",
		"PROCEDURAL_DETAIL": "Procedural Detail",
		"DIRT":              "Dirt",
		"SHOW_STATS":        "Show Render Stats",
		"GRAPHICS":          "Graphics",
		"INPUT":             "Input",
		"RENDERER":          "Renderer",
		"WEBGPU_REQUIRED":   "WebGPU is not available in this browser. SimpleFPS needs a browser with WebGPU support. Reload to try again?",
		"ERROR":             "Error",
		"GPU_LOST":          "The graphics device stopped responding. Reload to continue?",
		"LOAD_FAILED":       "The game failed to load. Reload to try again?",
		"LOOK_SENSITIVITY":  "Look Sensitivity",
		"CREDITS":           "Credits",
		"CREDITS_MAP":       "Map",
		"CREDITS_PICKUPS":   "Pickups",
		"CREDITS_WEAPONS":   "Weapons",
		"CREDITS_ROBOT":     "Robot",
	},
}

var currentLanguage = defaultLanguage

// InitTranslations initializes the active language dictionary based on navigator.language.
func InitTranslations() {
	if navigator != nil && navigator.language != "" {
		lang := navigator.language
		if _, ok := translations[lang]; ok {
			currentLanguage = lang
		}
	}
}

// SetLanguage sets the active language.
func SetLanguage(lang string) {
	currentLanguage = lang
}

// CurrentLanguage returns the active language code.
func CurrentLanguage() string {
	return currentLanguage
}

// Translate retrieves the localized string for a key, or "*UNKNOWN KEY*" if missing.
func Translate(key string) string {
	if dict, ok := translations[currentLanguage]; ok {
		if val, ok := dict[key]; ok {
			return val
		}
	}
	if currentLanguage != defaultLanguage {
		if dict, ok := translations[defaultLanguage]; ok {
			if val, ok := dict[key]; ok {
				return val
			}
		}
	}
	return "*UNKNOWN KEY*"
}
