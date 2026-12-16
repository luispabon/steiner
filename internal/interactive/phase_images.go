package interactive

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"

	"github.com/luispabon/steiner/internal/agent"
)

// phaseImageMarker matches the exact numeric composer marker the TUI writes
// into input text, such as [img-3].
var phaseImageMarker = regexp.MustCompile(`\[img-(\d+)\]`)

// phaseImageStore is the phase store's import/remove seam, satisfied by
// *agent.ImageStore. Tests wrap it to inject a failed write mid-import.
type phaseImageStore interface {
	Import(data []byte, mediaType string, width, height int) (agent.ImageRef, error)
	Remove(id string)
}

// importPhaseSteer copies every pasted image in steer into store and rewrites
// each attachment marker to its new local ID. Import is atomic per steer: every
// attachment is validated before any file is written, and a failed write
// removes what this call already copied. On failure it returns a clear error
// and no steer, so the caller reports it and keeps the original interactive
// references untouched. Text-only steers pass through unchanged. Any other
// [img-N] reference is left alone: IDs are phase-local, so a reference the
// phase cannot resolve fails its lookup. The source file path is never used.
func importPhaseSteer(steer agent.SteerMessage, store phaseImageStore) (agent.SteerMessage, error) {
	if len(steer.Images) == 0 {
		return steer, nil
	}
	if store == nil {
		return agent.SteerMessage{}, errors.New("phase image store is unavailable")
	}
	data := make([][]byte, len(steer.Images))
	for i, block := range steer.Images {
		decoded, err := decodePhaseImage(block)
		if err != nil {
			return agent.SteerMessage{}, phaseImageImportError(block.ID, err)
		}
		data[i] = decoded
	}
	images := make([]agent.ImageBlock, 0, len(steer.Images))
	replacements := make(map[string]string, len(steer.Images))
	imported := make([]string, 0, len(steer.Images))
	for i, block := range steer.Images {
		ref, err := store.Import(data[i], block.MediaType, block.Width, block.Height)
		if err != nil {
			for _, id := range imported {
				store.Remove(id)
			}
			return agent.SteerMessage{}, phaseImageImportError(block.ID, err)
		}
		imported = append(imported, ref.ID)
		replacements[block.ID] = ref.ID
		block.ID = ref.ID
		block.FilePath = ref.FilePath
		images = append(images, block)
	}
	return agent.SteerMessage{ID: steer.ID, Text: rewritePhaseMarkers(steer.Text, replacements), Images: images}, nil
}

// decodePhaseImage validates one block's inline bytes. The launching session's
// file path is deliberately unused: the bytes travel with the block.
func decodePhaseImage(block agent.ImageBlock) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(block.Data)
	if err != nil || len(data) == 0 {
		return nil, errors.New("image data is missing or invalid")
	}
	return data, nil
}

// rewritePhaseMarkers rewrites each exact composer marker that names an
// imported attachment to its new local ID. Every other marker is left
// unchanged: IDs are phase-local, and a reference the phase does not hold
// simply fails its lookup. Text outside markers is left alone.
func rewritePhaseMarkers(text string, replacements map[string]string) string {
	return phaseImageMarker.ReplaceAllStringFunc(text, func(marker string) string {
		id := "img-" + marker[len("[img-"):len(marker)-1]
		replacement, ok := replacements[id]
		if !ok {
			return marker
		}
		return "[" + replacement + "]"
	})
}

// phaseImageImportError names the attachment that stopped an atomic steer
// import.
func phaseImageImportError(id string, err error) error {
	if id == "" {
		return fmt.Errorf("steer image could not be imported: %w", err)
	}
	return fmt.Errorf("steer image %s could not be imported: %w", id, err)
}

// phaseSteerImageFailure is the warning text for a steer the phase refuses
// because one of its images could not be imported.
func phaseSteerImageFailure(err error) string {
	return "oneshot steer was not delivered: " + err.Error()
}

// phaseSteerImageDroppedText replaces the empty text of a correlated
// image-only steer whose images could not be imported. Without text the drain
// builds no delivery message and the submission is never acknowledged.
const phaseSteerImageDroppedText = "[image attachment could not be imported]"

// phaseSteerImporter returns the driver hook that imports queued steer images
// into store. Each queued steer imports atomically: a steer whose images cannot
// all be imported keeps its text and submission ID with the failed images
// dropped and a warning, so the driver still acknowledges the submission and
// its host does not wait for an ack that cannot come. A correlated steer left
// with no text takes phaseSteerImageDroppedText so it still drains. An untracked
// steer with no text is dropped. The hook runs under the driver lock and writes
// the pasted image files there; the clipboard paste path caps an image at 5 MiB
// and resizes it when it is oversized, so the write is bounded. Warnings come
// back to the driver because the hook must not emit events or do work that
// waits on the user or the network.
func phaseSteerImporter(store phaseImageStore) func([]agent.SteerMessage) ([]agent.SteerMessage, []string) {
	return func(steers []agent.SteerMessage) ([]agent.SteerMessage, []string) {
		processed := make([]agent.SteerMessage, 0, len(steers))
		var warnings []string
		for _, steer := range steers {
			imported, err := importPhaseSteer(steer, store)
			if err != nil {
				warnings = append(warnings, phaseSteerImageFailure(err))
				imported = agent.SteerMessage{ID: steer.ID, Text: steer.Text}
				if imported.ID == "" && imported.Text == "" {
					continue
				}
				if imported.Text == "" {
					imported.Text = phaseSteerImageDroppedText
				}
			}
			processed = append(processed, imported)
		}
		return processed, warnings
	}
}
