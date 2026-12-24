// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"regexp"
	"strconv"
	"strings"
)

// The error signature of a failed job (S9 of
// a study, docs/events.md
// "Error signature"). The agent (startup.sh, block "jobvm error
// signature") finds the first error line of the failed step in the step
// log pages of the runner, normalizes it, and writes the guest attribute
// AttrErrSig. The raw line never leaves the VM.
const (
	// AttrErrSig is "sig=<16 hex> lines=<n> shape=<text>": sig is the
	// first 16 hex characters of the SHA-256 of the normalized line,
	// lines is the count of "##[error]" lines of the job, and shape is
	// the normalized line with each word that is not in ShapeWords or
	// ShapeTypes replaced by a placeholder. shape is the last key: it
	// has spaces.
	AttrErrSig = "jobvm/errsig"
	// MaxErrShape is the longest shape in bytes.
	MaxErrShape = 120
	// maxErrLines limits the count of error lines.
	maxErrLines = 100_000
)

// ErrSig is the error signature of a job. A zero value: not known.
type ErrSig struct {
	Sig   string // 16 lowercase hex characters
	Shape string // at most MaxErrShape bytes; only allowed words
	Lines int64  // the "##[error]" lines of the job
}

var errSigRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ParseErrSig reads the value of AttrErrSig. A value without a valid
// sig gives a zero ErrSig. A guest is not trusted: the parser cleans the
// shape again with CleanShape.
func ParseErrSig(v string) ErrSig {
	head, shape, _ := strings.Cut(v, "shape=")
	var e ErrSig
	for _, f := range strings.Fields(head) {
		k, s, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		switch k {
		case "sig":
			if errSigRE.MatchString(s) {
				e.Sig = s
			}
		case "lines":
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				e.Lines = max(0, min(n, maxErrLines))
			}
		}
	}
	if e.Sig == "" {
		return ErrSig{}
	}
	e.Shape = CleanShape(shape)
	return e
}

// shapeToken splits a shape into placeholders, words, numbers, spaces
// and single other characters.
var shapeToken = regexp.MustCompile(`<(?:n|s|path|url|ip|email|uuid|hex|ts|dur|ver|id|secret|w)>|[A-Za-z_][A-Za-z0-9_]*|[0-9]+|\s+|.`)

var wJoin = regexp.MustCompile(`<w>(?:[./-]<w>)+`)

// shapePunct are the characters other than letters and digits that a
// shape keeps.
const shapePunct = `:;,.()[]{}!?=+*#/|-<>@&%$^~'"`

// ShapePlaceholders are the placeholders of a shape.
var ShapePlaceholders = map[string]bool{
	"<n>": true, "<s>": true, "<path>": true, "<url>": true, "<ip>": true, "<email>": true, "<uuid>": true,
	"<hex>": true, "<ts>": true, "<dur>": true, "<ver>": true, "<id>": true, "<secret>": true, "<w>": true,
}

// CleanShape keeps only the allowed parts of a shape: the placeholders,
// the words of ShapeWords (lower case, capitalized or upper case), the
// type names of ShapeTypes, and the characters of shapePunct. Each other
// word or number becomes "<w>" or "<n>". The agent does the same on the
// VM; this is a second check, because a guest is not trusted. The result
// has at most MaxErrShape bytes.
func CleanShape(s string) string {
	var b strings.Builder
	for _, t := range shapeToken.FindAllString(s, -1) {
		switch c := t[0]; {
		case ShapePlaceholders[t]:
			b.WriteString(t)
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			b.WriteByte(' ')
		case c >= '0' && c <= '9':
			b.WriteString("<n>")
		case c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
			b.WriteString(shapeWord(t))
		case len(t) == 1 && strings.IndexByte(shapePunct, c) >= 0:
			b.WriteByte(c)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	for {
		// "<w> <w>" and "<w>.<w>/<w>" are one "<w>".
		n := wJoin.ReplaceAllString(strings.ReplaceAll(out, "<w> <w>", "<w>"), "<w>")
		if n == out {
			break
		}
		out = n
	}
	return cutShape(out)
}

// shapeWord returns an allowed word, or "<w>".
func shapeWord(w string) string {
	if ShapeTypes[w] {
		return w
	}
	l := strings.ToLower(w)
	if !ShapeWords[l] {
		return "<w>"
	}
	if w == l || w == strings.ToUpper(w) || w == strings.ToUpper(l[:1])+l[1:] {
		return w
	}
	return "<w>"
}

// cutShape cuts a shape to MaxErrShape bytes at a space, or in a word
// when there is no space.
func cutShape(s string) string {
	if len(s) <= MaxErrShape {
		return s
	}
	s = s[:MaxErrShape]
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ShapeWords are the words that a shape keeps (lower case). The list is
// for errors of build tools, test tools, package managers and the
// runner. A word that is not in the list can be a name or a secret, so
// the shape replaces it. startup.sh has the same list (the test
// TestErrSigWordsMatch).
var ShapeWords = wordSet(ErrSigWords)

// ShapeTypes are the exception and error type names that a shape keeps
// (exact case).
var ShapeTypes = wordSet(ErrSigTypes)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// ErrSigWords is the text of ShapeWords: words separated by spaces.
const ErrSigWords = `
a about above access after again all already an and another any are argument arguments as asleep assert
assertion at attempt attribute authentication available bad be been before build builder building built
but by call called calls can cancel canceled cancelled cannot cargo caught check checks class client code
column command compilation compile compiled compiling complete completed conflict conflicting connect
connection constraint container could crate daemon deadlock declaration declared denied dependencies
dependency deprecated did different directory disk docker does done dpkg duplicate during e eacces
eai_again early econnrefused econnreset eexist ehostunreach eintegrity elifecycle empty end enetunreach
enoent enospc enotfound eof equal eresolve err error errors etarget etimedout exceeded exception exec
executable execute execution exist exists exit exited expected expecting fail failed failing fails
failure failures false fatal fault fetch field file files find for forbidden format found from function
get getaddrinfo go goal goroutine goroutines got gradle handling handshake has have head held host http
https hung if image implement import imported in incompatible index input install installed installing
instead interface internal into invalid is it item java javac key killed layer left length limit line
lint lock locked lookup main manifest match matched maven memory method missing module modules most must
mvn name named network nil no node non not npm null object of on one only open operation or out output
overflow package packages panic parse parsing permission pip pnpm pointer port process project pull push
python raise raised range rate read reason recent reference refused registry remote repository request
required requirement requirements reset resolution resolve resolved resolving response result returned
rpc run runner running runtime rustc satisfies satisfy scope segmentation server service signal size so
socket solve space stack status step stopped struct subprocess succeeded successfully such symbol syntax
target task tcp test tests than the there this thread time timed timeout to token too traceback true type
types unable unauthorized undefined unexpected unknown unreachable unresolved unsupported unused up use
used valid value values variable version versions vet want was were when while with without write wrong
yarn zero
`

// ErrSigTypes is the text of ShapeTypes: type names separated by spaces.
const ErrSigTypes = `
ArithmeticException ArrayIndexOutOfBoundsException AssertionError AttributeError BrokenPipeError
CalledProcessError ClassCastException ClassNotFoundException ConcurrentModificationException
ConnectionError ConnectionRefusedError ConnectionResetError ConnectTimeoutError EOFError Error Exception
FileNotFoundError FileNotFoundException HTTPSConnectionPool IllegalArgumentException
IllegalStateException ImportError IndentationError IndexError InterruptedException IOError IOException
JSONDecodeError KeyError LookupError MaxRetryError MemoryError ModuleNotFoundError NameError
NewConnectionError NoClassDefFoundError NoSuchElementException NoSuchMethodError NotImplementedError
NullPointerException NumberFormatException OSError OutOfMemoryError PermissionError RangeError
ReadTimeoutError RecursionError ReferenceError RuntimeError RuntimeException SocketException
SocketTimeoutException StackOverflowError SyntaxError SystemExit TimeoutError TimeoutException TypeError
UnicodeDecodeError UnicodeEncodeError UnsupportedOperationException ValueError ZeroDivisionError
`
