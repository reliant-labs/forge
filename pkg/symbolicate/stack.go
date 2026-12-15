package symbolicate

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// The formats ParseStack recognizes.
const (
	// FormatMetricKit is an MXCallStackTree: Apple's JSON, or the simplified
	// form opentelemetry-swift's MetricKitInstrumentation writes by default.
	FormatMetricKit = "metrickit"
	// FormatApple is Apple's text frames: a crash report's
	// `3  Shop  0x0000000100003cc8 0x100000000 + 15560`, or
	// Thread.callStackSymbols' `3  Shop  0x0000000100003cc8 main + 72`.
	FormatApple = "apple"
	// FormatJava is a JVM stack trace (Throwable.stackTraceToString).
	FormatJava = "java"
	// FormatJS is a JavaScript engine's error.stack (Hermes, JSC, V8).
	FormatJS = "js"
)

// Frame is one frame of a stack. The Raw fields are what the app reported;
// the rest is what symbolication made of it, or the raw frame read as it is
// when nothing resolved it.
type Frame struct {
	// Module is the binary (iOS), the bundle file (React Native) or empty
	// (Java, whose class is part of Function).
	Module string `json:"module,omitempty"`
	// Function is the function's display name: `Cart.checkout(discount:)`,
	// `com.example.Cart.checkout`, `checkout`.
	Function string `json:"function,omitempty"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Column   int    `json:"column,omitempty"`
	// Symbolicated is true when a debug file of the build resolved the frame.
	Symbolicated bool `json:"symbolicated,omitempty"`
	// InApp is true for the app's own code, as opposed to the system's,
	// the language runtime's or a well-known library's.
	InApp bool `json:"in_app,omitempty"`
	// Inlined is true for a frame the compiler inlined into the frame after
	// it: it has no address of its own.
	Inlined bool `json:"inlined,omitempty"`
	// Cause is the index of the exception the frame belongs to in a chained
	// Java trace (0: the thrown one, 1: its cause, ...).
	Cause int `json:"cause,omitempty"`

	// key is the frame's grouping key (Frame.Key), set by symbolication.
	key string

	// What the app reported.
	raw rawFrame
}

// Key is the frame's grouping key: the base name of its source file and its
// function, never a line. Empty for a frame symbolication did not resolve.
func (f Frame) Key() string { return f.key }

// rawFrame is a frame as reported, before symbolication.
type rawFrame struct {
	// Apple: the binary, its UUID (MetricKit only) and the offset of the
	// address into the binary's __TEXT segment; or a symbol and the offset
	// from it, when that is all callStackSymbols printed.
	binary, uuid string
	offset       uint64
	hasOffset    bool
	symbol       string
	symbolOffset uint64
	// Java: the class and method as reported, and the source file and line.
	// JS: the function, the file (a bundle) and the 1-based line and column.
	class, method, file string
	line, column        int
	// native is a JS frame with no position (`at map (native)`).
	native bool
	// hermesOffset is a Hermes bytecode position (`address at bundle:1:1234`),
	// whose column is a 0-based offset rather than a 1-based column.
	hermesOffset bool
	// returnAddress is an Apple frame whose address is where a call returns
	// to (every frame of callStackSymbols, every frame but a crash report's
	// first): the call itself is the byte before it.
	returnAddress bool
	text          string
}

// Stack is a parsed stack trace, innermost frame first.
type Stack struct {
	Format string  `json:"format"`
	Frames []Frame `json:"frames"`
	// Types are the exception types of a chained Java trace, outermost
	// first, as reported (Frame.Cause indexes it).
	Types []string `json:"types,omitempty"`
}

// ParseStack reads a stack trace (an exception.stacktrace attribute) in any
// format this package resolves. ok is false for text that holds no frame of a
// known format.
func ParseStack(text string) (Stack, bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return Stack{}, false
	}
	if strings.HasPrefix(t, "{") {
		if s, ok := parseMetricKit(t); ok {
			return s, true
		}
		return Stack{}, false
	}
	for _, parse := range []func(string) (Stack, bool){parseApple, parseJava, parseJS} {
		if s, ok := parse(t); ok {
			return s, true
		}
	}
	return Stack{}, false
}

// --- MetricKit -------------------------------------------------------------

type metricKitFrame struct {
	BinaryName string `json:"binaryName"`
	BinaryUUID string `json:"binaryUUID"`
	// offsetAddress (the simplified form) or offsetIntoBinaryTextSegment
	// (Apple's).
	OffsetAddress *uint64          `json:"offsetAddress"`
	OffsetText    *uint64          `json:"offsetIntoBinaryTextSegment"`
	SubFrames     []metricKitFrame `json:"subFrames"`
}

type metricKitStack struct {
	ThreadAttributed bool             `json:"threadAttributed"`
	Frames           []metricKitFrame `json:"callStackFrames"`
	RootFrames       []metricKitFrame `json:"callStackRootFrames"`
}

type metricKitTree struct {
	CallStacks []metricKitStack `json:"callStacks"`
	Tree       *struct {
		CallStacks []metricKitStack `json:"callStacks"`
	} `json:"callStackTree"`
}

// parseMetricKit reads the crashed thread's stack (threadAttributed) of a
// call stack tree, or the first one when none is attributed. Apple's root
// frames are the top of the stack and each subFrame the caller of its
// parent, so flattening depth first yields innermost first.
func parseMetricKit(t string) (Stack, bool) {
	var tree metricKitTree
	if err := json.Unmarshal([]byte(t), &tree); err != nil {
		return Stack{}, false
	}
	stacks := tree.CallStacks
	if len(stacks) == 0 && tree.Tree != nil {
		stacks = tree.Tree.CallStacks
	}
	if len(stacks) == 0 {
		return Stack{}, false
	}
	pick := stacks[0]
	for _, s := range stacks {
		if s.ThreadAttributed {
			pick = s
			break
		}
	}
	var flat []metricKitFrame
	var walk func(fs []metricKitFrame)
	walk = func(fs []metricKitFrame) {
		for _, f := range fs {
			flat = append(flat, f)
			walk(f.SubFrames)
		}
	}
	walk(pick.Frames)
	walk(pick.RootFrames)
	out := Stack{Format: FormatMetricKit}
	for _, f := range flat {
		off := f.OffsetAddress
		if off == nil {
			off = f.OffsetText
		}
		// The crashed thread's first frame is the faulting instruction;
		// every other is a return address.
		r := rawFrame{binary: f.BinaryName, uuid: normalizeUUID(f.BinaryUUID), returnAddress: len(out.Frames) > 0}
		if off != nil {
			r.offset, r.hasOffset = *off, true
		}
		r.text = f.BinaryName + " +" + strconv.FormatUint(r.offset, 10)
		out.Frames = append(out.Frames, rawAppleFrame(r))
	}
	return out, len(out.Frames) > 0
}

// --- Apple text --------------------------------------------------------------

// appleLineRE is one Apple text frame: index, binary (it may hold spaces, so
// it is everything up to the address), address, then either the load address
// (crash report) or a symbol (callStackSymbols), and the offset from it.
var appleLineRE = regexp.MustCompile(`^\s*(\d+)\s+(.+?)\s+0x([0-9a-fA-F]+)\s+(.+?)\s+\+\s+(\d+)\s*$`)

func parseApple(t string) (Stack, bool) {
	out := Stack{Format: FormatApple}
	for _, line := range strings.Split(t, "\n") {
		m := appleLineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		index, _ := strconv.Atoi(m[1])
		addr, err := strconv.ParseUint(m[3], 16, 64)
		if err != nil {
			continue
		}
		off, err := strconv.ParseUint(m[5], 10, 64)
		if err != nil {
			continue
		}
		r := rawFrame{binary: strings.TrimSpace(m[2]), text: strings.TrimSpace(line)}
		base := strings.TrimSpace(m[4])
		if strings.HasPrefix(base, "0x") {
			// A crash report: the image's load address, and the address's
			// offset from it. Its frame 0 is the faulting instruction.
			load, err := strconv.ParseUint(strings.TrimPrefix(base, "0x"), 16, 64)
			if err == nil && addr >= load {
				r.offset, r.hasOffset = addr-load, true
			}
			r.returnAddress = index > 0
		} else {
			// callStackSymbols: the nearest symbol dladdr found. A stripped
			// app's is often its Mach-O header, which IS the image base.
			// Every frame, the first too, is a call that has not returned.
			r.symbol, r.symbolOffset = base, off
			r.returnAddress = true
		}
		out.Frames = append(out.Frames, rawAppleFrame(r))
	}
	return out, len(out.Frames) > 0
}

func rawAppleFrame(r rawFrame) Frame {
	return Frame{Module: r.binary, Function: r.symbol, raw: r}
}

// --- Java --------------------------------------------------------------------

var (
	// `at com.example.Cart.checkout(Cart.kt:12)`, also `(Unknown Source)`,
	// `(Native Method)`, `(SourceFile)` and a module prefix
	// (`java.base/java.lang.Thread.run(Thread.java:833)`).
	javaFrameRE = regexp.MustCompile(`^\s*at\s+(?:[^\s/()]+/)?([^\s(]+)\.([^\s.(]+)\(([^)]*)\)\s*$`)
	// The exception line of a section: `java.lang.IllegalStateException: msg`
	// or `Caused by: ...`.
	javaCauseRE = regexp.MustCompile(`^\s*(?:Caused by:\s*)?([A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)+)(?::|\s*$)`)
)

func parseJava(t string) (Stack, bool) {
	out := Stack{Format: FormatJava}
	cause := -1
	for _, line := range strings.Split(t, "\n") {
		if m := javaFrameRE.FindStringSubmatch(line); m != nil {
			if cause < 0 {
				cause = 0
				out.Types = append(out.Types, "")
			}
			r := rawFrame{class: m[1], method: m[2], text: strings.TrimSpace(line)}
			loc := m[3]
			if file, ln, ok := strings.Cut(loc, ":"); ok {
				r.file = file
				r.line, _ = strconv.Atoi(ln)
			} else if loc != "Unknown Source" && loc != "Native Method" {
				r.file = loc
			}
			out.Frames = append(out.Frames, Frame{Function: r.class + "." + r.method, File: r.file, Line: r.line, Cause: cause, raw: r})
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "...") || strings.HasPrefix(trimmed, "Suppressed:") {
			continue
		}
		if m := javaCauseRE.FindStringSubmatch(line); m != nil && !strings.HasPrefix(trimmed, "at ") {
			cause++
			out.Types = append(out.Types, m[1])
		}
	}
	return out, len(out.Frames) > 0
}

// --- JavaScript ----------------------------------------------------------------

var (
	// V8 and Hermes: `at fn (file:1:2)`, `at file:1:2`, and Hermes's
	// `at fn (address at index.android.bundle:1:1234)`.
	jsV8RE = regexp.MustCompile(`^\s*at\s+(?:(.+?)\s+\()?(address at\s+)?(.+?):(\d+):(\d+)\)?\s*$`)
	// `at fn (native)` / `at fn (native code)`: no position.
	jsNativeRE = regexp.MustCompile(`^\s*at\s+(.+?)\s+\((?:native(?: code)?|\[native code\])\)\s*$`)
	// JSC: `fn@file:1:2`, the function possibly empty.
	jsJSCRE = regexp.MustCompile(`^\s*([^@\s]*)@(.+?):(\d+):(\d+)\s*$`)
)

func parseJS(t string) (Stack, bool) {
	out := Stack{Format: FormatJS}
	for _, line := range strings.Split(t, "\n") {
		trimmed := strings.TrimSpace(line)
		if m := jsNativeRE.FindStringSubmatch(line); m != nil {
			r := rawFrame{method: m[1], native: true, text: trimmed}
			out.Frames = append(out.Frames, Frame{Function: m[1], raw: r})
			continue
		}
		var fn, file, ln, col string
		hermes := false
		if m := jsV8RE.FindStringSubmatch(line); m != nil {
			fn, hermes, file, ln, col = m[1], m[2] != "", m[3], m[4], m[5]
		} else if m := jsJSCRE.FindStringSubmatch(line); m != nil {
			fn, file, ln, col = m[1], m[2], m[3], m[4]
		} else {
			continue
		}
		r := rawFrame{method: fn, file: file, hermesOffset: hermes, text: trimmed}
		r.line, _ = strconv.Atoi(ln)
		r.column, _ = strconv.Atoi(col)
		out.Frames = append(out.Frames, Frame{Module: baseName(file), Function: fn, File: file, Line: r.line, Column: r.column, raw: r})
	}
	return out, len(out.Frames) > 0
}

// baseName is the last element of a path or URL, without a query.
func baseName(p string) string {
	p, _, _ = strings.Cut(p, "?")
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	return p
}

// normalizeUUID is a UUID in its canonical spelling, upper case with dashes.
func normalizeUUID(s string) string {
	h := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
	if len(h) != 32 {
		return strings.ToUpper(strings.TrimSpace(s))
	}
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
