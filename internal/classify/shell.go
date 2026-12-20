// Package classify reads a shell command line well enough to answer two
// questions: can this command only read (so no snapshot is needed), and
// does it delete or move paths outside the project (which oops can't
// snapshot)?
//
// It deliberately does not try to decide whether a command is dangerous.
// Anything not provably read-only gets a snapshot, so a clever spelling of
// rm can't slip past it; the worst a misclassification can do here is
// cost one extra snapshot.
package classify

import (
	"runtime"
	"strings"
)

// Segment is one simple command: its words after quote removal, plus
// output redirection targets.
type Segment struct {
	Words     []string
	Redirects []string // targets of >, >>, &>, 1>, 2> etc. ("" when unknown)
	// Heredocs holds the bodies of here-documents (<<EOF ... EOF) and
	// here-strings (<<< word) fed to this command. They are its input,
	// not commands of the line, unless the command is a shell.
	Heredocs []string
}

// Parsed is a whole command line.
type Parsed struct {
	Segments []Segment
	// Dynamic is true when the line has command substitution, process
	// substitution, eval-like constructs or here-documents, which make
	// the words unknowable without running a shell.
	Dynamic bool
}

// Parse splits a bash/zsh/sh, PowerShell or cmd line into simple
// commands. It understands quotes, backslash escapes, ;, &, &&, ||, |,
// newlines, and redirections. It errs on the side of Dynamic=true.
// windowsPaths makes backslashes literal (except before a space, quote
// or newline), as Windows shells treat them.
var windowsPaths = runtime.GOOS == "windows"

func Parse(line string) Parsed {
	var p Parsed
	var seg Segment
	rs := []rune(line)
	var word strings.Builder
	inWord := false
	pendingRedirect := false
	pendingHereString := false
	// Here-documents declared on the current line; their bodies start
	// after the next newline. seg is the index of the segment they feed,
	// -2 while that segment is still being read, -1 if it had no words.
	type hereDoc struct {
		delim string
		strip bool // <<- strips leading tabs
		seg   int
	}
	var docs []hereDoc

	flushWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		if pendingHereString {
			seg.Heredocs = append(seg.Heredocs, w)
			pendingHereString = false
		} else if pendingRedirect {
			seg.Redirects = append(seg.Redirects, w)
			pendingRedirect = false
		} else {
			seg.Words = append(seg.Words, w)
		}
		word.Reset()
		inWord = false
	}
	flushSeg := func() {
		flushWord()
		if pendingRedirect {
			seg.Redirects = append(seg.Redirects, "")
			pendingRedirect = false
		}
		pendingHereString = false
		idx := -1
		if len(seg.Words) > 0 || len(seg.Redirects) > 0 || len(seg.Heredocs) > 0 {
			idx = len(p.Segments)
			p.Segments = append(p.Segments, seg)
		}
		for k := range docs {
			if docs[k].seg == -2 {
				docs[k].seg = idx
			}
		}
		seg = Segment{}
	}
	// readBodies consumes the here-document bodies that start at rs[i]
	// and returns the index of the last rune consumed.
	readBodies := func(i int) int {
		for _, d := range docs {
			var body strings.Builder
			for i < len(rs) {
				j := i
				for j < len(rs) && rs[j] != '\n' {
					j++
				}
				line := strings.TrimSuffix(string(rs[i:j]), "\r")
				i = j + 1
				if d.strip {
					line = strings.TrimLeft(line, "\t")
				}
				if line == d.delim {
					break
				}
				body.WriteString(line)
				body.WriteByte('\n')
			}
			if d.seg >= 0 && d.seg < len(p.Segments) {
				p.Segments[d.seg].Heredocs = append(p.Segments[d.seg].Heredocs, body.String())
			}
		}
		docs = nil
		return i - 1
	}

	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs) && windowsPaths && !strings.ContainsRune(" \t'\"\n", rs[i+1]):
			// PowerShell and cmd don't escape with backslashes, and
			// C:\Users\me must stay a path.
			word.WriteRune(c)
			inWord = true
		case c == '\\' && i+1 < len(rs):
			i++
			if rs[i] == '\n' {
				continue // line continuation
			}
			word.WriteRune(rs[i])
			inWord = true
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			word.WriteString(string(rs[i+1 : min(j, len(rs))]))
			inWord = true
			i = j
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) && (!windowsPaths || rs[j+1] == '"') {
					j++
					word.WriteRune(rs[j])
				} else {
					if rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(' {
						p.Dynamic = true
					}
					if rs[j] == '`' {
						p.Dynamic = true
					}
					word.WriteRune(rs[j])
				}
				j++
			}
			inWord = true
			i = j
		case c == '`':
			p.Dynamic = true
			word.WriteRune(c)
			inWord = true
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			p.Dynamic = true
			word.WriteRune(c)
			inWord = true
		case (c == '<' || c == '>') && i+1 < len(rs) && rs[i+1] == '(':
			p.Dynamic = true // process substitution
			word.WriteRune(c)
			inWord = true
		case c == '<' && i+1 < len(rs) && rs[i+1] == '<':
			// Here-document or here-string: the command's input. It makes
			// the line Dynamic (a shell may run it), but it's not words.
			p.Dynamic = true
			flushWord()
			if i+2 < len(rs) && rs[i+2] == '<' {
				i += 2
				pendingHereString = true
				continue
			}
			i++
			d := hereDoc{seg: -2}
			if i+1 < len(rs) && rs[i+1] == '-' {
				d.strip = true
				i++
			}
			j := i + 1
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			var delim strings.Builder
			for j < len(rs) && !strings.ContainsRune(" \t\n\r;&|<>()", rs[j]) {
				switch rs[j] {
				case '\'', '"': // 'EOF' and "EOF" quote the delimiter
					q := rs[j]
					j++
					for j < len(rs) && rs[j] != q {
						delim.WriteRune(rs[j])
						j++
					}
				case '\\':
					if j+1 < len(rs) {
						j++
						delim.WriteRune(rs[j])
					}
				default:
					delim.WriteRune(rs[j])
				}
				j++
			}
			d.delim = delim.String()
			i = min(j, len(rs)) - 1
			if d.delim == "" || isDigits(d.delim) {
				break // $((1<<2)) shifts; it isn't a here-document
			}
			docs = append(docs, d)
		case c == '\n' && len(docs) > 0:
			flushSeg()
			i = readBodies(i + 1)
		case c == ';' || c == '\n' || c == '\r':
			flushSeg()
		case c == '&':
			if i+1 < len(rs) && rs[i+1] == '>' { // &> file
				flushWord()
				i++
				if i+1 < len(rs) && rs[i+1] == '>' {
					i++
				}
				pendingRedirect = true
				continue
			}
			if i+1 < len(rs) && rs[i+1] == '&' {
				i++
			}
			flushSeg()
		case c == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				i++
			}
			flushSeg()
		case c == '>':
			// A preceding fd number ("2>") is part of the operator.
			if inWord && isDigits(word.String()) {
				word.Reset()
				inWord = false
			} else {
				flushWord()
			}
			if i+1 < len(rs) && (rs[i+1] == '>' || rs[i+1] == '|') {
				i++
			}
			if i+1 < len(rs) && rs[i+1] == '&' { // 2>&1, >&2: duplicating a descriptor
				i++
				j := i + 1
				for j < len(rs) && (rs[j] >= '0' && rs[j] <= '9' || rs[j] == '-') {
					j++
				}
				i = j - 1
				continue
			}
			pendingRedirect = true
		case c == '<':
			flushWord() // input redirection reads only; the next word is a file name
			j := i + 1
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			for j < len(rs) && !strings.ContainsRune(" \t;&|\n", rs[j]) {
				j++
			}
			i = j - 1
		case c == ' ' || c == '\t':
			flushWord()
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	flushSeg()
	return p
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

// wrapperValueFlags lists, for each wrapper command, the options that
// take a value (so "sudo -u deploy git push" runs git, not "deploy").
var wrapperValueFlags = map[string][]string{
	"env":     {"-u", "--unset", "-C", "--chdir", "-S", "--split-string"},
	"sudo":    {"-u", "--user", "-g", "--group", "-C", "--close-from", "-D", "--chdir", "-h", "--host", "-p", "--prompt", "-r", "--role", "-t", "--type", "-U", "--other-user", "-T", "--command-timeout"},
	"doas":    {"-u", "-C"},
	"nice":    {"-n", "--adjustment"},
	"time":    {"-f", "--format", "-o", "--output"},
	"timeout": {"-s", "--signal", "-k", "--kill-after"},
	"stdbuf":  {"-i", "--input", "-o", "--output", "-e", "--error"},
	"ionice":  {"-c", "--class", "-n", "--classdata", "-p", "--pid"},
	"exec":    {"-a"},
	"nohup":   nil, "command": nil, "builtin": nil, "&": nil, ".": nil,
}

// Command returns the words of a segment from the command name on, with
// leading variable assignments and wrappers (env, sudo, time, nice,
// timeout, nohup, command, exec...) and their options removed.
func (s Segment) Command() []string {
	ws := s.Words
	for len(ws) > 0 {
		w := ws[0]
		if eq := strings.IndexByte(w, '='); eq > 0 && !strings.ContainsAny(w[:eq], "/-.") {
			ws = ws[1:] // FOO=bar cmd
			continue
		}
		name := base(w)
		valueFlags, ok := wrapperValueFlags[name]
		if !ok {
			break
		}
		ws = ws[1:]
		for len(ws) > 0 && strings.HasPrefix(ws[0], "-") && len(ws[0]) > 1 {
			f := ws[0]
			ws = ws[1:]
			if f == "--" {
				break
			}
			if name == "env" && (f == "-S" || f == "--split-string") && len(ws) > 0 {
				// env -S 'cmd args': the value is the command line.
				ws = append(splitWords(ws[0]), ws[1:]...)
				break
			}
			if takesValue(f, valueFlags) && len(ws) > 0 {
				ws = ws[1:]
			}
		}
		if name == "timeout" && len(ws) > 0 {
			ws = ws[1:] // the duration
		}
	}
	return ws
}

// takesValue reports whether option f (possibly a cluster like -Eu)
// consumes the next word.
func takesValue(f string, valueFlags []string) bool {
	if strings.Contains(f, "=") {
		return false
	}
	if strings.HasPrefix(f, "--") {
		return in(f, valueFlags...)
	}
	// -u, or a cluster whose last letter takes a value (-Eu). A value
	// letter in the middle has its value attached (-uroot).
	for k := 1; k < len(f); k++ {
		if in("-"+string(f[k]), valueFlags...) {
			return k == len(f)-1
		}
	}
	return false
}

func splitWords(line string) []string {
	var out []string
	for _, s := range Parse(line).Segments {
		out = append(out, s.Words...)
	}
	return out
}

// Name returns the command name of a segment with any leading variable
// assignments, wrappers and folder prefix removed, lower-cased, without
// .exe, .cmd or .bat. The remaining arguments are returned too.
func (s Segment) Name() (string, []string) {
	ws := s.Command()
	if len(ws) == 0 {
		return "", nil
	}
	return base(ws[0]), ws[1:]
}

func base(w string) string {
	if i := strings.LastIndexAny(w, `/\`); i >= 0 {
		w = w[i+1:]
	}
	w = strings.ToLower(w)
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		w = strings.TrimSuffix(w, ext)
	}
	return w
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
