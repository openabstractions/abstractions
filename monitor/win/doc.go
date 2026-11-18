// Package win is the window this project draws on the desktop: the platform's
// own window class, controls and message loop, reached through syscall.
//
// Only the Windows build draws anything. Everywhere else the control panel is
// the page, and only the folder picker's title (WithDirectoryTitle) builds.
package win
