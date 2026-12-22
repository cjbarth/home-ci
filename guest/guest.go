// Package guest holds the files that run in the VMs while a base builds or a
// job starts (AGENTS.md, Where code runs). The binary carries them, so a host
// needs nothing but home-ci.
package guest

import "embed"

//go:embed autounattend.xml *.sh *.ps1 *.service
var Files embed.FS
