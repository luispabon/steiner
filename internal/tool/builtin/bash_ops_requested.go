package builtin

import (
	"path"
	"slices"
	"strings"
)

// bashOpsRequested counts the transfer commands in a bash command by fixed
// label: cp, cp_recursive, mv, rm, rm_recursive, mkdir, ln, rsync, and git_mv.
// The counts are a lower bound. Commands inside bash -c, sh -c, eval, xargs,
// find -exec, aliases, functions, and variable-expanded names are not counted,
// and $(...) and backticks are split like subshells, so they are not reliably
// counted either. Only labels leave this function: no argument, path, or
// command text is returned. A nil result means command is not a string; an
// empty map means the command parsed with no transfer commands.
func bashOpsRequested(input map[string]any) map[string]int {
	command, ok := input["command"].(string)
	if !ok {
		return nil
	}
	counts := make(map[string]int)
	for _, words := range bashSimpleCommands(command) {
		if label := bashTransferLabel(words); label != "" {
			counts[label]++
		}
	}
	return counts
}

// bashPrefixCommands run the command in their later words. Their leading flags,
// and for env their assignments, are skipped before the command word.
var bashPrefixCommands = map[string]bool{
	"sudo": true, "env": true, "command": true, "builtin": true,
	"time": true, "nohup": true, "exec": true,
}

// bashTransparentWords may precede a command word without being one.
var bashTransparentWords = map[string]bool{
	"{": true, "}": true, "!": true, "if": true, "then": true, "else": true,
	"elif": true, "while": true, "until": true, "do": true,
}

// bashSeparators end a simple command when unquoted. "&" is listed only after
// the redirection check in step, so "&>" is never a separator.
const bashSeparators = ";|&()`"

// bashRedirectOps are the redirection operators, longest first so that <<<
// and <<- match before <<.
var bashRedirectOps = []string{"&>>", "<<<", "<<-", "<<", "&>", ">>", ">&", ">|", "<&", "<>", "<", ">"}

// bashPending says how the next completed word is used.
type bashPending int

const (
	pendNone bashPending = iota
	pendTarget
	pendDelim
	pendDelimTabs
)

// bashHeredoc is a heredoc whose body starts after the current line.
type bashHeredoc struct {
	delim string
	tabs  bool
}

// bashSplitter walks a command once and collects its simple commands as lists
// of unquoted words. Redirections are dropped and heredoc bodies are skipped.
type bashSplitter struct {
	s        string
	i        int
	cmds     [][]string
	words    []string
	word     strings.Builder
	inWord   bool
	pending  bashPending
	heredocs []bashHeredoc
}

// bashSimpleCommands returns the simple commands of s as word lists. An
// unterminated quote stops the scan, and the command open at that point is
// dropped because its words are incomplete.
func bashSimpleCommands(s string) [][]string {
	p := &bashSplitter{s: s}
	if p.run() {
		p.endCommand()
	}
	return p.cmds
}

// run scans the whole input. It returns false when a quote is unterminated.
func (p *bashSplitter) run() bool {
	for p.i < len(p.s) {
		if !p.step() {
			return false
		}
	}
	return true
}

// step consumes one token. It returns false when a quote is unterminated.
func (p *bashSplitter) step() bool {
	c := p.s[p.i]
	switch {
	case c == '\'':
		return p.singleQuoted()
	case c == '"':
		return p.doubleQuoted()
	case c == '\\':
		p.escaped()
	case c == ' ' || c == '\t':
		p.endWord()
		p.i++
	case c == '\n':
		p.endCommand()
		p.i++
		p.skipHeredocs()
	case c == '<' || c == '>' || (c == '&' && p.redirectsAt()):
		p.redirect()
	case strings.IndexByte(bashSeparators, c) >= 0:
		p.endCommand()
		p.i++
	default:
		p.add(c)
		p.i++
	}
	return true
}

// redirectsAt reports whether the "&" at p.i starts "&>" or "&>>".
func (p *bashSplitter) redirectsAt() bool {
	return p.i+1 < len(p.s) && p.s[p.i+1] == '>'
}

// redirect consumes a redirection operator. A pending file descriptor number
// such as the 2 in 2>f is not a word, and the operator's target is dropped.
func (p *bashSplitter) redirect() {
	if p.pending == pendNone && p.inWord && isBashDigits(p.word.String()) {
		p.word.Reset()
		p.inWord = false
	} else {
		p.endWord()
	}
	op := bashRedirectOp(p.s[p.i:])
	p.i += len(op)
	switch op {
	case "<<":
		p.pending = pendDelim
	case "<<-":
		p.pending = pendDelimTabs
	default:
		p.pending = pendTarget
	}
}

// bashRedirectOp returns the longest redirection operator at the start of rest.
func bashRedirectOp(rest string) string {
	for _, op := range bashRedirectOps {
		if strings.HasPrefix(rest, op) {
			return op
		}
	}
	return rest[:1]
}

// singleQuoted copies a single-quoted run, which has no escapes. It returns
// false when the quote is unterminated.
func (p *bashSplitter) singleQuoted() bool {
	end := strings.IndexByte(p.s[p.i+1:], '\'')
	if end < 0 {
		return false
	}
	p.word.WriteString(p.s[p.i+1 : p.i+1+end])
	p.inWord = true
	p.i += end + 2
	return true
}

// doubleQuoted copies a double-quoted run. A backslash escapes only ", \, $,
// backtick, and newline. It returns false when the quote is unterminated.
func (p *bashSplitter) doubleQuoted() bool {
	p.inWord = true
	p.i++
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return true
		case c == '\\' && p.i+1 < len(p.s) && strings.IndexByte("\"\\$`\n", p.s[p.i+1]) >= 0:
			if next := p.s[p.i+1]; next != '\n' {
				p.word.WriteByte(next)
			}
			p.i += 2
		default:
			p.word.WriteByte(c)
			p.i++
		}
	}
	return false
}

// escaped handles a backslash outside quotes. The next byte is literal, and an
// escaped newline is a line continuation that adds nothing.
func (p *bashSplitter) escaped() {
	if p.i+1 >= len(p.s) {
		p.i++
		return
	}
	if next := p.s[p.i+1]; next != '\n' {
		p.add(next)
	}
	p.i += 2
}

// add appends one byte to the current word.
func (p *bashSplitter) add(c byte) {
	p.word.WriteByte(c)
	p.inWord = true
}

// endWord completes the current word. It is dropped as a redirection target,
// recorded as a heredoc delimiter, or appended to the command, as pending says.
func (p *bashSplitter) endWord() {
	if !p.inWord {
		return
	}
	text := p.word.String()
	p.word.Reset()
	p.inWord = false
	pending := p.pending
	p.pending = pendNone
	switch pending {
	case pendTarget:
	case pendDelim, pendDelimTabs:
		p.heredocs = append(p.heredocs, bashHeredoc{delim: text, tabs: pending == pendDelimTabs})
	default:
		if len(p.words) == 0 && bashTransparentWords[text] {
			return
		}
		p.words = append(p.words, text)
	}
}

// endCommand completes the current word and the simple command it belongs to.
func (p *bashSplitter) endCommand() {
	p.endWord()
	p.pending = pendNone
	if len(p.words) > 0 {
		p.cmds = append(p.cmds, p.words)
	}
	p.words = nil
}

// skipHeredocs moves past the bodies of the heredocs opened on the line that
// just ended. A body ends at a line equal to its delimiter, with leading tabs
// removed for <<-, or at the end of input.
func (p *bashSplitter) skipHeredocs() {
	for _, h := range p.heredocs {
		for p.i < len(p.s) {
			line := p.s[p.i:]
			if nl := strings.IndexByte(line, '\n'); nl >= 0 {
				line = line[:nl]
				p.i += nl + 1
			} else {
				p.i = len(p.s)
			}
			if h.tabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
		}
	}
	p.heredocs = nil
}

// bashTransferLabel returns the fixed label for one simple command, or "" when
// the command is not a transfer.
func bashTransferLabel(words []string) string {
	words = bashCommandWords(words)
	if len(words) == 0 {
		return ""
	}
	name := path.Base(words[0])
	args := words[1:]
	switch name {
	case "cp":
		if bashHasFlag(args, []string{"--recursive", "--archive"}, "rRa") {
			return "cp_recursive"
		}
		return "cp"
	case "rm":
		if bashHasFlag(args, []string{"--recursive"}, "rR") {
			return "rm_recursive"
		}
		return "rm"
	case "mv", "mkdir", "ln", "rsync":
		return name
	case "git":
		if bashGitSubcommand(args) == "mv" {
			return "git_mv"
		}
	}
	return ""
}

// bashCommandWords drops the leading assignments and prefix commands, with
// their flags, so the first word left is the command name.
func bashCommandWords(words []string) []string {
	for len(words) > 0 {
		if isBashAssignment(words[0]) {
			words = words[1:]
			continue
		}
		name := path.Base(words[0])
		if !bashPrefixCommands[name] {
			return words
		}
		words = words[1:]
		for len(words) > 0 && (strings.HasPrefix(words[0], "-") || name == "env" && isBashAssignment(words[0])) {
			words = words[1:]
		}
	}
	return words
}

// bashHasFlag reports whether args carry one of the long flags, or a short
// flag cluster containing a letter from shorts. Flag scanning stops at "--".
func bashHasFlag(args, long []string, shorts string) bool {
	for _, a := range args {
		switch {
		case a == "--":
			return false
		case slices.Contains(long, a):
			return true
		case len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.ContainsAny(a[1:], shorts):
			return true
		}
	}
	return false
}

// bashGitSubcommand returns the first git argument that is not a flag or a
// flag value (-C and -c take one), or "" when there is none.
func bashGitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-C" || a == "-c" {
			i++ // the flag takes a value
			continue
		}
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// isBashAssignment reports whether word is a NAME=value assignment.
func isBashAssignment(word string) bool {
	name, _, ok := strings.Cut(word, "=")
	if !ok || name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// isBashDigits reports whether s is a non-empty run of ASCII digits.
func isBashDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
