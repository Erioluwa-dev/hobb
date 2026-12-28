package heavy

import (
	"regexp"
	"strings"
)

// part is one simple command: its words with quotes and redirections removed.
type part struct {
	words []string
	// sure is false from the first construct this reader does not follow.
	// Such parts can still veto, but never make a command heavy.
	sure bool
}

type reader struct {
	s        string
	i        int
	parts    []part
	words    []string
	word     strings.Builder
	inWord   bool
	skipWord bool // the next word is a redirection target
	unsure   bool
	heredocs []heredoc
	// pipeEnd is where the first pipeline stops in s, 0 until then.
	pipeEnd int
	piped   bool // a "|" still waits for its command
	// compound is set when the first pipeline opens a construct whose own
	// separators are not where that pipeline stops.
	compound bool
}

// split reads just enough shell to find the simple commands in s.
func split(s string) *reader {
	r := &reader{s: s}
	for r.i < len(r.s) {
		r.step()
	}
	r.end()
	if r.pipeEnd == 0 {
		r.pipeEnd = len(s)
	}
	return r
}

// separate marks the end of the first pipeline at n, once it has a command. A
// here-document still to be read belongs to it.
func (r *reader) separate(n int) {
	if r.pipeEnd == 0 && len(r.parts) > 0 && !r.piped && len(r.heredocs) == 0 {
		r.pipeEnd = n
	}
}

func (r *reader) at(n int) byte {
	if r.i+n < len(r.s) {
		return r.s[r.i+n]
	}
	return 0
}

func (r *reader) add(s string) {
	r.word.WriteString(s)
	r.inWord = true
}

func (r *reader) endWord() {
	if !r.inWord {
		return
	}
	if r.skipWord {
		r.skipWord = false
	} else {
		r.words = append(r.words, r.word.String())
		switch r.word.String() {
		case "{", "[[", "if", "for", "while", "until", "case", "select", "function", "coproc":
			r.opens()
		}
	}
	r.word.Reset()
	r.inWord = false
}

func (r *reader) opens() {
	if r.pipeEnd == 0 {
		r.compound = true
	}
}

func (r *reader) end() {
	r.endWord()
	r.skipWord = false
	if len(r.words) == 0 {
		return
	}
	w := r.words
	for len(w) > 0 {
		switch w[0] {
		case "if", "while", "until":
			r.unsure = true
		case "{", "}", "!", "then", "do", "else", "elif":
		case "for", "case", "select", "function", "coproc":
			r.unsure = true
			w = nil
			continue
		default:
			r.parts = append(r.parts, part{w, !r.unsure})
			r.piped = false
			w = nil
			continue
		}
		w = w[1:]
	}
	r.words = nil
}

func (r *reader) step() {
	c := r.s[r.i]
	switch c {
	case ' ', '\t', '\r':
		r.endWord()
		r.i++
	case '\n':
		r.end()
		r.i++
		r.skipHeredocs()
		r.separate(min(r.i, len(r.s)))
	case ';':
		r.end()
		r.separate(r.i)
		r.i++
	case '|':
		r.end()
		if r.at(1) == '|' {
			r.separate(r.i)
			r.i += 2
			return
		}
		r.piped = true
		r.i++
		if r.at(0) == '&' {
			r.i++
		}
	case '&':
		if r.at(1) == '>' {
			r.endWord()
			r.i++
			return
		}
		r.end()
		r.separate(r.i)
		r.i++
		if r.at(0) == '&' {
			r.i++
		}
	case '(':
		if r.at(1) == ')' && (r.inWord || len(r.words) > 0) { // a function
			r.unsure = true
		}
		r.end()
		r.opens()
		r.i++
	case ')':
		r.end()
		r.i++
	case '<', '>':
		r.redirect()
	case '#':
		if r.inWord {
			r.add("#")
			r.i++
			return
		}
		if n := strings.IndexByte(r.s[r.i:], '\n'); n >= 0 {
			r.i += n
		} else {
			r.i = len(r.s)
		}
	case '\\':
		if n := r.at(1); n != '\n' && n != 0 {
			r.add(string(n))
		}
		r.i += 2
	case '\'':
		n := strings.IndexByte(r.s[r.i+1:], '\'')
		if n < 0 {
			r.broken()
			return
		}
		r.add(r.s[r.i+1 : r.i+1+n])
		r.i += n + 2
	case '"':
		r.double()
	case '`':
		r.backtick()
	case '$':
		r.dollar()
	default:
		r.add(string([]byte{c}))
		r.i++
	}
}

// broken gives up at an unfinished quote or bracket; its part no longer counts.
func (r *reader) broken() {
	r.unsure = true
	r.i = len(r.s)
}

func (r *reader) double() {
	r.i++
	r.add("")
	for r.i < len(r.s) {
		switch c := r.s[r.i]; c {
		case '"':
			r.i++
			return
		case '\\':
			if n := r.at(1); n == '"' || n == '\\' || n == '$' || n == '`' {
				r.add(string(n))
			} else if n != '\n' {
				r.add(r.s[r.i:min(r.i+2, len(r.s))])
			}
			r.i += 2
		case '`':
			r.backtick()
		case '$':
			if r.at(1) == '(' {
				r.dollar()
				continue
			}
			r.add("$")
			r.i++
		default:
			r.add(string([]byte{c}))
			r.i++
		}
	}
	r.broken()
}

func (r *reader) backtick() {
	r.unsure = true
	for r.i++; r.i < len(r.s); r.i++ {
		switch r.s[r.i] {
		case '\\':
			r.i++
		case '`':
			r.i++
			r.add("`")
			return
		}
	}
	r.broken()
}

func (r *reader) dollar() {
	switch r.at(1) {
	case '(':
		if r.at(2) != '(' { // $(( )) is only arithmetic
			r.unsure = true
		}
		r.i++
		r.brackets()
	case '\'':
		for j := r.i + 2; j < len(r.s); j++ {
			switch r.s[j] {
			case '\\':
				j++
			case '\'':
				r.add(r.s[r.i+2 : j])
				r.i = j + 1
				return
			}
		}
		r.broken()
	default:
		// ${x:-a;b} holds a separator that separates nothing.
		if r.at(1) == '{' {
			body, _, closed := strings.Cut(r.s[r.i:], "}")
			if !closed || strings.ContainsAny(body, ";&|\n") {
				r.opens()
			}
		}
		r.add("$")
		r.i++
	}
}

// brackets skips from a "(" to its match, stepping over quoted text.
func (r *reader) brackets() {
	depth, quote := 0, byte(0)
	for ; r.i < len(r.s); r.i++ {
		c := r.s[r.i]
		switch {
		case c == '\\' && quote != '\'':
			r.i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				r.i++
				r.add("$()")
				return
			}
		}
	}
	r.broken()
}

func (r *reader) redirect() {
	if r.at(1) == '(' { // process substitution
		r.unsure = true
		r.i++
		r.brackets()
		return
	}
	// A number right before the arrow is a file descriptor, not a word.
	if r.inWord && strings.Trim(r.word.String(), "0123456789") == "" {
		r.word.Reset()
		r.inWord = false
	}
	r.endWord()
	if r.at(0) == '<' && r.at(1) == '<' && r.at(2) != '<' {
		r.heredoc()
		return
	}
	for r.i < len(r.s) && strings.IndexByte("<>&|", r.s[r.i]) >= 0 {
		r.i++
	}
	r.skipWord = true
}

type heredoc struct {
	end string
	// tabs is set by <<-, which alone lets the closing word be indented.
	tabs bool
}

// A delimiter that can be read for certain: one word, bare or quoted whole.
var delimiter = regexp.MustCompile(`^(\\?[A-Za-z0-9_.-]+|'[A-Za-z0-9_.-]+'|"[A-Za-z0-9_.-]+")$`)

func (r *reader) heredoc() {
	var h heredoc
	r.i += 2
	if r.at(0) == '-' {
		h.tabs = true
		r.i++
	}
	for r.at(0) == ' ' || r.at(0) == '\t' {
		r.i++
	}
	start := r.i
	for r.i < len(r.s) && strings.IndexByte(" \t\n;&|<>()", r.s[r.i]) < 0 {
		r.i++
	}
	word := r.s[start:r.i]
	// Without knowing where the body ends, nothing after it can be trusted.
	if !delimiter.MatchString(word) {
		r.unsure = true
	}
	if h.end = strings.NewReplacer("'", "", `"`, "", `\`, "").Replace(word); h.end != "" {
		r.heredocs = append(r.heredocs, h)
	}
}

// skipHeredocs steps over the bodies that begin after this line, so that their
// text is not read as commands. One that never ends takes all the rest.
func (r *reader) skipHeredocs() {
	for len(r.heredocs) > 0 && r.i < len(r.s) {
		line, rest, _ := strings.Cut(r.s[r.i:], "\n")
		r.i = len(r.s) - len(rest)
		h := r.heredocs[0]
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.end {
			r.heredocs = r.heredocs[1:]
		}
	}
}
