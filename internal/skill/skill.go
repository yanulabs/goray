// Package skill embeds the goray agent skill shipped with the binary.
package skill

import _ "embed"

// Name is the canonical skill name and destination directory name.
const Name = "goray"

//go:embed SKILL.md
var content []byte

// Content returns a copy of the embedded SKILL.md content.
func Content() []byte {
	return append([]byte(nil), content...)
}
