//go:build windows && !panel

package win

import (
	"strings"
	"unsafe"
)

// COLORREF values (0x00BBGGRR). The palette is presentation only: the
// prompt's level selects its header band; it grants no operating-system right.
type permissionColors struct {
	background, header, text, headerText, border   uint32
	button, hover, pressed, disabled, disabledText uint32
	accent, accentText, link                       uint32
	// area is the button row below the body, line the one line between
	// them. edge, edgeTop and edgeBottom frame a standard button.
	area, line, edge, edgeTop, edgeBottom uint32
	accentHover, accentPressed            uint32
}

// permissionLayer is one colour of the lower part of the window: color, or
// the colour of the role named in from, at alpha/255 over the role named in
// over. An empty over makes it opaque. source names the WinUI 3 theme
// resource it comes from (microsoft-ui-xaml Common_themeresources_any,
// Button_themeresources and ContentDialog_themeresources).
type permissionLayer struct {
	source     string
	color      uint32
	from, over string
	alpha      uint8
}

// permissionLowerStyle is the one table of the body, the button row and the
// buttons, in the order each role is computed. Each row holds the light and
// the dark theme.
var permissionLowerStyle = []struct {
	role        string
	light, dark permissionLayer
}{
	{"area", permissionLayer{source: "SolidBackgroundFillColorBase", color: 0x00f3f3f3, alpha: 255},
		permissionLayer{source: "SolidBackgroundFillColorBase", color: 0x00202020, alpha: 255}},
	{"background", permissionLayer{source: "LayerFillColorAlt", color: 0x00ffffff, alpha: 255},
		permissionLayer{source: "LayerFillColorAlt", color: 0x00ffffff, over: "area", alpha: 0x0d}},
	{"line", permissionLayer{source: "CardStrokeColorDefault", color: 0, over: "background", alpha: 0x0f},
		permissionLayer{source: "CardStrokeColorDefault", color: 0, over: "background", alpha: 0x19}},
	{"button", permissionLayer{source: "ControlFillColorDefault", color: 0x00ffffff, over: "area", alpha: 0xb3},
		permissionLayer{source: "ControlFillColorDefault", color: 0x00ffffff, over: "area", alpha: 0x0f}},
	{"hover", permissionLayer{source: "ControlFillColorSecondary", color: 0x00f9f9f9, over: "area", alpha: 0x80},
		permissionLayer{source: "ControlFillColorSecondary", color: 0x00ffffff, over: "area", alpha: 0x15}},
	{"pressed", permissionLayer{source: "ControlFillColorTertiary", color: 0x00f9f9f9, over: "area", alpha: 0x4d},
		permissionLayer{source: "ControlFillColorTertiary", color: 0x00ffffff, over: "area", alpha: 0x08}},
	{"disabled", permissionLayer{source: "ControlFillColorDisabled", color: 0x00f9f9f9, over: "area", alpha: 0x4d},
		permissionLayer{source: "ControlFillColorDisabled", color: 0x00ffffff, over: "area", alpha: 0x0b}},
	{"edge", permissionLayer{source: "ControlStrokeColorDefault", color: 0, over: "area", alpha: 0x0f},
		permissionLayer{source: "ControlStrokeColorDefault", color: 0x00ffffff, over: "area", alpha: 0x12}},
	{"edgeTop", permissionLayer{source: "ControlStrokeColorDefault", color: 0, over: "area", alpha: 0x0f},
		permissionLayer{source: "ControlStrokeColorSecondary", color: 0x00ffffff, over: "area", alpha: 0x18}},
	{"edgeBottom", permissionLayer{source: "ControlStrokeColorSecondary", color: 0, over: "area", alpha: 0x29},
		permissionLayer{source: "ControlStrokeColorDefault", color: 0x00ffffff, over: "area", alpha: 0x12}},
	{"accent", permissionLayer{source: "AccentFillColorDefault (the window's own accent)", color: 0x00c06700, alpha: 255},
		permissionLayer{source: "AccentFillColorDefault (the window's own accent)", color: 0x00ffc24c, alpha: 255}},
	{"accentHover", permissionLayer{source: "AccentFillColorSecondary", from: "accent", over: "area", alpha: 0xe6},
		permissionLayer{source: "AccentFillColorSecondary", from: "accent", over: "area", alpha: 0xe6}},
	// WinUI's 80 % leaves white text at 4.0:1 on the light accent; 87 % is
	// the least that holds 4.5:1.
	{"accentPressed", permissionLayer{source: "AccentFillColorTertiary, raised to 87 % for 4.5:1", from: "accent", over: "area", alpha: 0xde},
		permissionLayer{source: "AccentFillColorTertiary", from: "accent", over: "area", alpha: 0xcc}},
	{"text", permissionLayer{source: "the window's own body text", color: 0x00222222, alpha: 255},
		permissionLayer{source: "TextFillColorPrimary", color: 0x00ffffff, alpha: 255}},
	{"accentText", permissionLayer{source: "TextOnAccentFillColorPrimary", color: 0x00ffffff, alpha: 255},
		permissionLayer{source: "TextOnAccentFillColorPrimary", color: 0x00000000, alpha: 255}},
	{"link", permissionLayer{source: "the window's own link text", color: 0x00b45e00, alpha: 255},
		permissionLayer{source: "the window's own link text", color: 0x00ffc24c, alpha: 255}},
	// WinUI's disabled text (36 %) is below 4.5:1; the light value is the
	// window's own #717171 darkened to the least that holds 4.5:1.
	{"disabledText", permissionLayer{source: "the window's own disabled text", color: 0x00707070, alpha: 255},
		permissionLayer{source: "the window's own disabled text", color: 0x00ababab, alpha: 255}},
}

// permissionBlend lays top at alpha/255 over base, channel by channel.
func permissionBlend(base, top uint32, alpha uint8) uint32 {
	var c uint32
	for shift := 0; shift < 24; shift += 8 {
		b, t := int(base>>shift&255), int(top>>shift&255)
		c |= uint32((t*int(alpha)+b*(255-int(alpha))+127)/255) << shift
	}
	return c
}

func permissionLowerColors(dark bool) map[string]uint32 {
	roles := make(map[string]uint32, len(permissionLowerStyle))
	for _, row := range permissionLowerStyle {
		layer := row.light
		if dark {
			layer = row.dark
		}
		color := layer.color
		if layer.from != "" {
			color = roles[layer.from]
		}
		if layer.over != "" {
			color = permissionBlend(roles[layer.over], color, layer.alpha)
		}
		roles[row.role] = color
	}
	return roles
}

// permissionHeaders are the header band and its text for each level, in the
// light and dark app themes. They follow the light UAC banners, which keep
// their colours in dark mode: blue (#76B9ED) with dark text (#00334D) sampled
// from a Windows 10 UAC dialog, gray for a verified publisher's ordinary
// request, and yellow (#E3AA00) and orange (#FF9A42) chosen at the sampled
// blue's luminance with the same dark text.
var permissionHeaders = map[PromptLevel][2][2]uint32{
	//                  light {band, text}        dark {band, text}
	PromptLevelBlue:   {{0x00edb976, 0x004d3300}, {0x00edb976, 0x004d3300}},
	PromptLevelGray:   {{0x00e8e8e8, 0x00222222}, {0x00383838, 0x00ffffff}},
	PromptLevelYellow: {{0x0000aae3, 0x004d3300}, {0x0000aae3, 0x004d3300}},
	PromptLevelOrange: {{0x00429aff, 0x004d3300}, {0x00429aff, 0x004d3300}},
}

// permissionDarkMode reads the app theme the person chose; a capture fixture
// replaces it to draw the other theme without changing the setting.
var permissionDarkMode = appDarkMode

func permissionThemeColors(dark bool, level PromptLevel) permissionColors {
	r := permissionLowerColors(dark)
	c := permissionColors{background: r["background"], text: r["text"],
		button: r["button"], hover: r["hover"], pressed: r["pressed"], disabled: r["disabled"], disabledText: r["disabledText"],
		accent: r["accent"], accentText: r["accentText"], link: r["link"],
		area: r["area"], line: r["line"], edge: r["edge"], edgeTop: r["edgeTop"], edgeBottom: r["edgeBottom"],
		accentHover: r["accentHover"], accentPressed: r["accentPressed"]}
	c.border = c.edgeBottom
	theme := 0
	if dark {
		theme = 1
	}
	header := permissionHeaders[level.known()][theme]
	c.header, c.headerText = header[0], header[1]
	return c
}

func permissionConsentPair(choices []QuestionChoice) bool {
	return len(choices) == 2 && ((choices[0].Value == "allow" && choices[1].Value == "refuse") ||
		(choices[0].Value == "refuse" && choices[1].Value == "allow"))
}

func permissionChoiceLabel(choice QuestionChoice, pair bool) string {
	if pair {
		// The presenter's "Don't allow" stays (the box folder question,
		// ruling 31(a) of 2026-11-24); every other refusal reads Not now.
		if choice.Value == "refuse" {
			if choice.Label == "Don't allow" {
				return choice.Label
			}
			return "Not now"
		}
		// An Allow keeps a lifetime it names ("Allow for one hour").
		if choice.Value == "allow" && !strings.HasPrefix(choice.Label, "Allow ") {
			return "Allow"
		}
	}
	return choice.Label
}

func permissionDefaultButton(prompt QuestionPrompt, result bool) int32 {
	if !result && permissionConsentPair(prompt.Choices) {
		return questionDefaultButton(prompt.Choices, "refuse")
	}
	return questionDefaultButton(prompt.Choices, prompt.Default)
}

var (
	permissionScaledIcon = comctl32.NewProc("LoadIconWithScaleDown")
	permissionRedraw     = user32.NewProc("RedrawWindow")
)

// permissionRequesterIcon returns the requester's own icon at size pixels, or
// the generic application icon when program is empty or carries no icon.
// program is the verified program the Panel selected (an empty one is a script
// host or an unmatched asker); this never takes a path from display prose.
// Only a path identity.LocalPath accepts is read: a UNC path, a device or
// \\?\GLOBALROOT path and a network drive are never opened, so no share is
// contacted and no credential leaves the machine. Extraction runs off the UI
// thread for at most permissionIconDeadline. It reads the icon resource as
// data, never executes the requester, and cannot upgrade the retained
// verification. An owned icon is destroyed by the caller.
func permissionRequesterIcon(program string, size int) (icon uintptr, owned, fromProgram bool) {
	if icon = programIcon(program, size); icon != 0 {
		return icon, true, true
	}
	if size > 0 && permissionScaledIcon.Find() == nil {
		if hr, _, _ := permissionScaledIcon.Call(0, idiApplication, uintptr(size), uintptr(size), uintptr(unsafe.Pointer(&icon))); hr == 0 && icon != 0 {
			return icon, true, false
		}
		icon = 0
	}
	icon, _, _ = loadIcon.Call(0, idiApplication) // shared generic application icon
	return icon, false, false
}
