// The mark of the work Syfter's Coder bot develops ($coder), told apart from
// the user's own by its head branch.
package main

import (
	"os"
	"strings"
)

// coderBranch says whether a branch is one the Coder bot pushes: it ends in
// "-coder" ("syf2-7176-coder", "syf2-6600-v2-coder"). A branch that only
// starts with the word ("coder-label-ids") is somebody else's.
func coderBranch(branch string) bool {
	return strings.HasSuffix(strings.ToLower(branch), "-coder")
}

// coderMark is the $coder token of a space on the Coder bot's work: the robot
// of Nerd Fonts (nf-md-robot). ASMETA_CODER_MARK replaces it ("" turns it
// off).
func coderMark() string {
	if v, ok := os.LookupEnv("ASMETA_CODER_MARK"); ok {
		return v
	}
	return "\U000f06a9"
}
