// Package assets holds files shipped inside the binary.
package assets

import _ "embed"

//go:embed SKILL.md
var Skill string

// VideoTemplate renders compositions in the browser for video review and export.
//
//go:embed video-template.html
var VideoTemplate []byte
