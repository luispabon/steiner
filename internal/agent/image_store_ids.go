package agent

import (
	"regexp"
	"strconv"
)

// imageIDPattern matches a bare img-N identifier exactly, anchored so prose or
// file paths such as /shots/img-20240101.png are not treated as image IDs.
var imageIDPattern = regexp.MustCompile(`^img-(\d+)$`)

// imageRefPattern matches an image ID inside a rendered placeholder
// ("[image img-N:") or a composer marker ("[img-N]"). A bare "img-N" in prose
// or a file path (e.g. /shots/img-20240101.png) must not raise the ID floor.
var imageRefPattern = regexp.MustCompile(`\[image img-(\d+):|\[img-(\d+)\]`)

// NextImageIDFloor returns 1 + the highest N in image placeholders or composer
// markers across the lineage's message contents and summary prefixes, or 1 when
// there are none.
func NextImageIDFloor(l ConversationLineage) int {
	highest := 0
	for _, gen := range l.Generations {
		highest = max(highest, highestImageRefInMessages(gen.SummaryPrefix), highestImageRefInMessages(gen.Messages))
	}
	return highest + 1
}

// highestImageID returns the highest N among the refs' img-N IDs, or 0.
func highestImageID(refs []ImageRef) int {
	highest := 0
	for _, ref := range refs {
		if n, ok := parseImageIDNumber(ref.ID); ok && n > highest {
			highest = n
		}
	}
	return highest
}

// highestImageRefInMessages returns the highest N among image references in the
// messages' content, or 0. Only rendered placeholders ("[image img-N:") and
// composer markers ("[img-N]") count; a bare "img-N" in prose or a file path is
// not an image reference.
func highestImageRefInMessages(messages []Message) int {
	highest := 0
	for _, msg := range messages {
		for _, match := range imageRefPattern.FindAllStringSubmatch(msg.Content, -1) {
			digits := match[1]
			if digits == "" {
				digits = match[2]
			}
			n, err := strconv.Atoi(digits)
			if err == nil && n > highest {
				highest = n
			}
		}
	}
	return highest
}

// parseImageIDNumber extracts N from a bare "img-N" identifier, rejecting any
// string that carries surrounding text.
func parseImageIDNumber(id string) (int, bool) {
	match := imageIDPattern.FindStringSubmatch(id)
	if match == nil {
		return 0, false
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return n, true
}
