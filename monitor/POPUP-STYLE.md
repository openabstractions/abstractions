# Question window style

The native question window on Windows 11 is drawn by
`monitor/win/permission_dialog_windows.go` with the colours of
`monitor/win/permission_theme_windows.go`. Older Windows and any layout that
cannot fit show the same question in a TaskDialog with the same frame.

Changes need a before/after picture and the owner's yes.

## Decisions in force

- **Plain questions.** One plain question naming the app and the action, at
  most one short body sentence, verb buttons. Paths, ids, expiry and rights
  notes sit behind Show details. Every window is titled "OpenAbstractions".
- **Book only.** The window renders only Book occurrences. The Panel asks
  nothing through it.
- **Level band.** The header band carries the level that `promptLevelFor`
  chooses: orange for an administrative tier, every item of a collection or a
  script host; blue for a verified publisher, the Panel's own program and
  OpenAbstractions' own words; yellow otherwise. Gray stays drawable. The
  level is presentation only and grants nothing.
- **Band colours.** They follow the light UAC banners in both themes: blue
  `#76B9ED`, yellow `#E3AA00`, orange `#FF9A42`, all with text `#00334D`; gray
  `#E8E8E8` with `#222222`, dark `#383838` with `#FFFFFF`.
- **Frame.** The title bar and border take the band colour with the band's
  text colour, and the corners stay square.
- **Order.** Band with the question, the requester's icon, name and publisher
  line, the body, Show details, the footer, then the buttons. Tab and screen
  readers follow the same order.
- **Default.** The safe answer is the default and is highlighted. Allow, once
  and never are never defaults. Escape and the close box mean Not now.
- **Arming.** Answer buttons arm 500 ms after the window appears.
- **Equal buttons.** All buttons of one question have the same width and fill
  the row with 8 px between them when every label fits; otherwise each takes
  its label's width and the buttons wrap into rows.
- **Focus mark.** The window opens with it hidden on every control, whatever
  the session's last input was. Tab, Shift+Tab, the arrow keys or an access
  key in the window show it until the window closes. It is 2 px in the text
  colour outside and 1 px in the background colour inside.
- **Dark controls.** In the dark theme the scrolling text boxes take
  `DarkMode_Explorer` and the budget box `DarkMode_CFD`; where that theme is
  missing they keep the light look.
- **High contrast** keeps the system colours and the native button frames.
- **Contrast.** Every text reads at 4.5:1 or more in every state
  (`TestPermissionLowerStyleTextContrast`).

## Lower part: WinUI 3 values

Sources: microsoft-ui-xaml `Common_themeresources_any.xaml`,
`Button_themeresources.xaml` and `ContentDialog_themeresources.xaml`. The
table `permissionLowerStyle` holds each value with its resource name; a
percentage is the resource's alpha over the colour named after "over".

| Role | Resource | Light | Dark |
|---|---|---|---|
| Button row | SolidBackgroundFillColorBase | `#F3F3F3` | `#202020` |
| Body | LayerFillColorAlt | `#FFFFFF` | 5 % white over row = `#2B2B2B` |
| Line between | CardStrokeColorDefault | 6 % black over body | 10 % black over body |
| Button | ControlFillColorDefault | 70 % white = `#FBFBFB` | 6 % white |
| Hover | ControlFillColorSecondary | 50 % `#F9F9F9` | 8 % white |
| Pressed | ControlFillColorTertiary | 30 % `#F9F9F9` | 3 % white |
| Disabled | ControlFillColorDisabled | 30 % `#F9F9F9` | 4 % white |
| Edge, 1 px | ControlStrokeColorDefault | 6 % black | 7 % white |
| Edge bottom (light), top (dark) | ControlStrokeColorSecondary | 16 % black | 9 % white |
| Highlighted | AccentFillColorDefault | `#0067C0` | `#4CC2FF` |
| Highlighted hover | AccentFillColorSecondary | 90 % accent over row | 90 % |
| Highlighted pressed | AccentFillColorTertiary | **87 %** (WinUI 80 %) | 80 % |
| Text on highlighted | TextOnAccentFillColorPrimary | `#FFFFFF` | `#000000` |
| Body text | | `#222222` | `#FFFFFF` (TextFillColorPrimary) |
| Link | | `#005EB4` | `#4CC2FF` |
| Disabled text | | **`#707070`** (was `#717171`) | `#ABABAB` |

The highlighted button has no edge. Buttons have 4 px corners, smoothed over
the colour behind them. Row colours over the button row: all buttons; over
the body: Show details and Get a key.

Two values differ from WinUI for contrast:

- Light highlighted pressed: 80 % of the accent over the row is `#3183CA`,
  where white text reads 4.0:1. 87 % is the least that reads 4.5:1 and stays
  lighter than hover.
- Light disabled text: WinUI's 36 % black reads below 4.5:1. The window's
  own `#717171` reads 4.48:1 on the disabled fill; `#707070` is the least
  change that reads 4.5:1.

## Pictures

`TestPopupStyleRender` in `monitor/win` draws fixture prompts through
`ShowQuestion` on a private desktop nobody switches to, at 100, 150 and
200 %, light and dark. Set `OA_POPUP_STYLE_DIR` to a folder holding
`fixtures-<set>/*.json`; a fixture's `Render` member adds a credential form,
the answered state or the keyboard focus mark. Nothing appears on screen.

## Open questions

- The asks CONTRACT says gray for a trusted publisher; `promptLevelFor`
  chooses blue. One of them changes.
- The macOS question panel has no level band; whether the level maps to the
  icon badge and text alone is undecided.
