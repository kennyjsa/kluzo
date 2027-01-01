package guard

import (
	"path"
	"slices"
	"strings"
)

// command is one simple command of a shell script: its words (the program
// first, assignments and wrappers removed) and the targets of its redirections.
type command struct {
	words     []string
	redirects []string
}

// wrappers run the command that follows their options. shells run a script
// given with -c.
var (
	wrappers = map[string]bool{"env": true, "sudo": true, "doas": true, "nohup": true, "time": true, "command": true, "exec": true,
		"nice": true, "timeout": true, "setsid": true, "stdbuf": true, "xargs": true, "watch": true, "builtin": true, "ionice": true}
	shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true}
)

// maxDepth bounds the recursion into scripts inside scripts.
const maxDepth = 8

// commands splits a shell script into its simple commands. It over-approximates
// on purpose: command substitutions, subshells, `bash -c` scripts and `eval`
// are parsed as scripts of their own, so a forbidden command cannot hide in
// them. It is not a shell: what it cannot see (an interpreter that opens a file
// itself) is left to the check of the diff after the round.
func commands(script string, depth int) []command {
	if depth > maxDepth {
		return nil
	}
	var out []command
	for _, c := range split(script, depth) {
		out = append(out, unwrap(c, depth)...)
	}
	return out
}

// splitter is the state of split: the commands found so far, the command and
// the word being built, and the position in the script.
type splitter struct {
	rs    []rune
	depth int
	i     int
	out   []command
	cur   command
	word  strings.Builder
	have  bool // a word is being built (an empty quoted string counts)
	redo  bool // the next word is a redirection target
}

// split tokenizes the script into simple commands, honoring quotes and escapes.
func split(script string, depth int) []command {
	s := &splitter{rs: []rune(script), depth: depth}
	for ; s.i < len(s.rs); s.i++ {
		s.step()
	}
	s.endCommand()
	return s.out
}

func (s *splitter) flushWord() {
	if !s.have {
		return
	}
	w := s.word.String()
	s.word.Reset()
	s.have = false
	if s.redo {
		s.cur.redirects = append(s.cur.redirects, w)
		s.redo = false
		return
	}
	s.cur.words = append(s.cur.words, w)
}

func (s *splitter) endCommand() {
	s.flushWord()
	if len(s.cur.words) > 0 || len(s.cur.redirects) > 0 {
		s.out = append(s.out, s.cur)
	}
	s.cur = command{}
	s.redo = false
}

// peekIs reports whether the rune after the current one is r.
func (s *splitter) peekIs(r rune) bool {
	return s.i+1 < len(s.rs) && s.rs[s.i+1] == r
}

// step consumes the rune at s.i, and whatever it opens.
func (s *splitter) step() {
	r := s.rs[s.i]
	switch {
	case r == '\\' && s.i+1 < len(s.rs):
		s.i++
		s.word.WriteRune(s.rs[s.i])
		s.have = true
	case r == '\'':
		s.singleQuoted()
	case r == '"':
		s.doubleQuoted()
	case r == '`':
		end := indexRune(s.rs, '`', s.i+1)
		s.out = append(s.out, commands(string(s.rs[s.i+1:end]), s.depth+1)...)
		s.i = end
	case r == '$' && s.peekIs('('):
		end := matchParen(s.rs, s.i+1)
		s.out = append(s.out, commands(string(s.rs[s.i+2:end]), s.depth+1)...)
		s.word.WriteString("$")
		s.have, s.i = true, end
	case r == ' ' || r == '\t':
		s.flushWord()
	case strings.ContainsRune("\n;&|(){}", r):
		s.separator(r)
	case r == '>' || r == '<':
		s.redirect(r)
	case r == '#' && !s.have:
		for s.i < len(s.rs) && s.rs[s.i] != '\n' {
			s.i++
		}
		s.endCommand()
	default:
		s.word.WriteRune(r)
		s.have = true
	}
}

func (s *splitter) singleQuoted() {
	end := indexRune(s.rs, '\'', s.i+1)
	s.word.WriteString(string(s.rs[s.i+1 : end]))
	s.have, s.i = true, end
}

func (s *splitter) doubleQuoted() {
	j := s.i + 1
	for ; j < len(s.rs) && s.rs[j] != '"'; j++ {
		if s.rs[j] == '\\' && j+1 < len(s.rs) {
			j++
		}
	}
	j = min(j, len(s.rs))
	inner := string(s.rs[s.i+1 : j])
	s.out = append(s.out, substitutions(inner, s.depth)...)
	s.word.WriteString(inner)
	s.have, s.i = true, j
}

// separator handles the runes that end a simple command.
func (s *splitter) separator(r rune) {
	if r == '&' && s.peekIs('>') { // &> file
		s.i++
		s.flushWord()
		s.redo = true
		return
	}
	s.endCommand()
}

// redirect handles > and <, with the fd number glued to them.
func (s *splitter) redirect(r rune) {
	// An fd number glued to the operator (2>file) is not a word.
	if s.have && isDigits(s.word.String()) {
		s.word.Reset()
		s.have = false
	} else {
		s.flushWord()
	}
	for s.peekIs('>') || s.peekIs('|') {
		s.i++
	}
	if s.peekIs('&') { // 2>&1: a descriptor, not a file
		s.i++
		return
	}
	s.redo = r == '>'
}

// substitutions parses the $(...) and `...` found inside double quotes.
func substitutions(s string, depth int) []command {
	var out []command
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		switch {
		case rs[i] == '$' && i+1 < len(rs) && rs[i+1] == '(':
			end := matchParen(rs, i+1)
			out = append(out, commands(string(rs[i+2:end]), depth+1)...)
			i = end
		case rs[i] == '`':
			end := indexRune(rs, '`', i+1)
			out = append(out, commands(string(rs[i+1:end]), depth+1)...)
			i = end
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// indexRune returns the index of the first r at or after from, or len(rs).
func indexRune(rs []rune, r rune, from int) int {
	for i := from; i < len(rs); i++ {
		if rs[i] == r {
			return i
		}
	}
	return len(rs)
}

// matchParen returns the index of the parenthesis that closes the one at open,
// or len(rs).
func matchParen(rs []rune, open int) int {
	depth := 0
	for i := open; i < len(rs); i++ {
		switch rs[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(rs)
}

// unwrap drops leading assignments and looks through wrappers, shells and
// eval, returning the commands they run, the wrapper command included.
func unwrap(c command, depth int) []command {
	for len(c.words) > 0 && isAssignment(c.words[0]) {
		c.words = c.words[1:]
	}
	if len(c.words) == 0 {
		return []command{c}
	}
	out := []command{c}
	prog := path.Base(c.words[0])
	args := c.words[1:]
	switch {
	case prog == "eval":
		out = append(out, commands(strings.Join(args, " "), depth+1)...)
	case shells[prog]:
		for i, a := range args {
			if strings.HasPrefix(a, "-") && strings.Contains(a, "c") && !strings.HasPrefix(a, "--") && i+1 < len(args) {
				out = append(out, commands(args[i+1], depth+1)...)
				break
			}
		}
	case wrappers[prog]:
		if rest := skipWrapperOptions(prog, args); len(rest) > 0 {
			out = append(out, unwrap(command{words: rest}, depth+1)...)
		}
		// Whatever the options looked like, a git or gh later in the line is judged.
		for j, a := range args {
			if hosting[path.Base(a)] || path.Base(a) == "git" {
				out = append(out, command{words: args[j:]})
				break
			}
		}
	}
	return out
}

func isAssignment(w string) bool {
	i := strings.Index(w, "=")
	if i <= 0 {
		return false
	}
	for _, r := range w[:i] {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// optionsWithValue lists, per wrapper, the options whose next word is their value.
var optionsWithValue = map[string][]string{
	"sudo": {"-u", "-g", "-h", "-p", "-r", "-t", "-C", "-D", "-U"}, "doas": {"-u", "-C"},
	"env": {"-u", "-C", "-S"}, "timeout": {"-s", "-k"}, "nice": {"-n"}, "ionice": {"-c", "-n", "-p"},
	"xargs": {"-n", "-I", "-L", "-P", "-s", "-d", "-E"}, "stdbuf": {"-i", "-o", "-e"}, "watch": {"-n", "-d"},
}

// skipWrapperOptions removes the options and the leading arguments of a
// wrapper (assignments of env, the duration of timeout) and returns the
// command that is left.
func skipWrapperOptions(prog string, args []string) []string {
	i := 0
	for i < len(args) && (strings.HasPrefix(args[i], "-") || isAssignment(args[i])) {
		if slices.Contains(optionsWithValue[prog], args[i]) {
			i++ // the value of the option
		}
		i++
	}
	if (prog == "timeout" || prog == "nice" || prog == "watch") && i < len(args) && !strings.HasPrefix(args[i], "-") && startsWithDigit(args[i]) {
		i++ // the duration, or the niceness
	}
	return args[i:]
}

func startsWithDigit(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }
