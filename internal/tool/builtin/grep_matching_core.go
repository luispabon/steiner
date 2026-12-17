// This file incorporates work from Dive (https://github.com/deepnoodle-ai/dive)
// which is licensed under Apache 2.0. The original work has been modified.
//
// Copyright 2024 DeepNoodle Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package builtin

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type grepMatch struct {
	file       string
	lineNumber int
	column     int
	line       string
}

// runeColumn converts a byte offset within line into a 1-based rune column.
func runeColumn(line string, byteOffset int) int {
	return utf8.RuneCountInString(line[:byteOffset]) + 1
}

// grepFileScan is the outcome of scanning one file. binary marks a file that
// was skipped as binary without being matched, so traversal can count it apart
// from a readable file whose content simply had no match.
type grepFileScan struct {
	file       grepFileResult
	hasMatches bool
	binary     bool
}

func grepSearchFile(ctx context.Context, path, relPath string, re *regexp.Regexp, multiline bool) (grepFileScan, error) {
	select {
	case <-ctx.Done():
		return grepFileScan{}, ctx.Err()
	default:
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return grepFileScan{}, fmt.Errorf("read %s: %w", relPath, err)
	}

	if isBinary(content) {
		return grepFileScan{binary: true}, nil
	}

	contentText := normalizeGrepContent(content)
	lines := grepContentLines(contentText)
	matches := grepLineMatches(lines, contentText, relPath, re, multiline)
	if len(matches) == 0 {
		return grepFileScan{}, nil
	}

	return grepFileScan{
		file: grepFileResult{
			file:       relPath,
			lines:      lines,
			matches:    matches,
			matchCount: len(matches),
		},
		hasMatches: true,
	}, nil
}

const grepUTF8BOM = "\xef\xbb\xbf"

// normalizeGrepContent strips a leading UTF-8 BOM and normalizes CRLF line
// endings before matching so anchors and displayed text agree.
func normalizeGrepContent(content []byte) string {
	text := strings.TrimPrefix(string(content), grepUTF8BOM)
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// grepContentLines splits normalized content into real lines. A trailing
// newline terminates the last line but does not create an extra empty line.
func grepContentLines(contentText string) []string {
	if contentText == "" {
		return nil
	}
	lines := strings.Split(contentText, "\n")
	if strings.HasSuffix(contentText, "\n") {
		return lines[:len(lines)-1]
	}
	return lines
}

func grepLineMatches(lines []string, contentText, relPath string, re *regexp.Regexp, multiline bool) []grepMatch {
	if multiline {
		return grepMultilineMatches(lines, contentText, relPath, re)
	}
	return grepSingleLineMatches(lines, relPath, re)
}

func grepSingleLineMatches(lines []string, relPath string, re *regexp.Regexp) []grepMatch {
	matches := make([]grepMatch, 0)
	for i, line := range lines {
		loc := re.FindStringIndex(line)
		if loc == nil {
			continue
		}
		matches = append(matches, grepMatch{
			file:       relPath,
			lineNumber: i + 1,
			column:     runeColumn(line, loc[0]),
			line:       strings.TrimRight(line, "\r"),
		})
	}
	return matches
}

func grepMultilineMatches(lines []string, contentText, relPath string, re *regexp.Regexp) []grepMatch {
	lineMatched := make([]bool, len(lines))
	lineColumn := make([]int, len(lines))
	lineStarts := grepLineStarts(lines)
	matchIndexes := re.FindAllStringIndex(contentText, -1)
	for _, matchIndex := range matchIndexes {
		if !grepMarkMatchedLines(lineMatched, lines, lineStarts, matchIndex[0], matchIndex[1]) {
			continue
		}
		startLine := grepLineForOffset(lineStarts, matchIndex[0])
		if lineColumn[startLine] == 0 {
			lineColumn[startLine] = runeColumn(lines[startLine], matchIndex[0]-lineStarts[startLine])
		}
	}

	matches := make([]grepMatch, 0)
	for i, matched := range lineMatched {
		if !matched {
			continue
		}
		matches = append(matches, grepMatch{
			file:       relPath,
			lineNumber: i + 1,
			column:     lineColumn[i],
			line:       strings.TrimRight(lines[i], "\r"),
		})
	}
	return matches
}

// grepLineForOffset returns the index of the line containing the given byte
// offset into the joined content text, given each line's starting offset.
func grepLineForOffset(lineStarts []int, offset int) int {
	if len(lineStarts) == 0 {
		return 0
	}
	line := sort.Search(len(lineStarts), func(i int) bool {
		return lineStarts[i] > offset
	}) - 1
	if line < 0 {
		return 0
	}
	return line
}

func grepLineStarts(lines []string) []int {
	lineStarts := make([]int, len(lines))
	offset := 0
	for i, line := range lines {
		lineStarts[i] = offset
		offset += len(line)
		if i < len(lines)-1 {
			offset++
		}
	}
	return lineStarts
}

func grepMarkMatchedLines(lineMatched []bool, lines []string, lineStarts []int, matchStart, matchEnd int) bool {
	if len(lines) == 0 || len(lineStarts) == 0 {
		return false
	}
	finalLine := len(lines) - 1
	contentEnd := lineStarts[finalLine] + len(lines[finalLine])
	if matchStart > contentEnd {
		return false
	}
	if matchStart == contentEnd {
		lineMatched[finalLine] = true
		return true
	}
	if matchEnd == matchStart {
		matchEnd++
	}

	firstLine := grepLineForOffset(lineStarts, matchStart)
	lastOffset := matchEnd - 1
	if lastOffset >= contentEnd {
		lastOffset = contentEnd - 1
	}
	lastLine := grepLineForOffset(lineStarts, lastOffset)
	for i := firstLine; i <= lastLine; i++ {
		lineMatched[i] = true
	}
	return true
}
