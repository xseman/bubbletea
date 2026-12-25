package tea

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"io"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"charm.land/cvt"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// rowsFrame is a full-screen frame of styled rows, each closing its styles
// and hyperlinks, with wide runes in some; the rows in dirty carry one of
// the things a row drawn on its own would leave out: a style or a link left
// open, a sequence waiting for a cell, a mark for the row above.
func rowsFrame(rng *rand.Rand, w, h int, dirty map[int]bool) string {
	words := []string{"plain", "\x1b[1mbold\x1b[m", "\x1b[38;5;196mred\x1b[m", "世界", "\x1b]8;;https://x.y\x07link\x1b]8;;\x07", "😀", "\x1b[48;2;10;20;30m bg \x1b[m"}
	open := []string{"\x1b[7mopen", "\x1b]8;;https://x.y\x07open", "\x9d8;;https://x.y\x9copen", "\x1b]8;id=1;\x07", "\x1b_Gx\x1b\\", "\x1b[1", "\x1b]0;title", "\xe4\xb8\x96\xe7"}
	rows := make([]string, h)
	for y := range rows {
		k := -1 // the row's flaw: one of open, or the mark when len(open)
		if dirty[y] {
			k = rng.IntN(len(open) + 1)
		}
		if k == len(open) && rng.IntN(3) == 0 { // a row of nothing but a sequence waiting for a cell
			rows[y] = "\x1b_Gx\x1b\\"
			continue
		}
		var b strings.Builder
		if k == len(open) {
			b.WriteString("\u0301")
		}
		for n := 0; n < w; n += 6 {
			b.WriteString(words[rng.IntN(len(words))])
			b.WriteByte(' ')
		}
		if k >= 0 && k < len(open) {
			b.WriteString(open[k])
		} else {
			b.WriteString("\x1b[m")
		}
		rows[y] = b.String()
	}
	return strings.Join(rows, "\n")
}

// TestCursedRenderer_changedRows: a frame that redraws only its changed rows
// leaves the buffer as a frame drawn whole does, cell for cell, whether its
// rows can be drawn apart or not, and when they scrolled, under either width
// method.
func TestCursedRenderer_changedRows(t *testing.T) {
	t.Parallel()

	for _, m := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
		const w, h = 60, 12
		rng := rand.New(rand.NewPCG(1, 2))
		r := newCursedRenderer(io.Discard, []string{"TERM=xterm-256color"}, w, h)
		r.start()
		r.setWidthMethod(m)

		rows := strings.Split(rowsFrame(rng, w, h, nil), "\n")
		for i := range 1500 {
			for range rng.IntN(3) + 1 { // a few rows change, the rest stay
				y := rng.IntN(h)
				rows[y] = strings.Split(rowsFrame(rng, w, h, map[int]bool{y: i%7 == 0}), "\n")[y]
			}
			if i%5 == 0 { // or scroll, by one row or a few, either way
				n := rng.IntN(h-1) + 1
				rows = append(rows[n:], rows[:n]...)
			}

			v := NewView(strings.Join(rows, "\n"))
			v.AltScreen = true
			r.render(v)
			if _, err := r.flush(false); err != nil {
				t.Fatal(err)
			}

			want := uv.NewScreenBuffer(w, h)
			want.Method = m
			uv.NewStyledString(v.Content).Draw(want, want.Bounds())
			for y := range h {
				if got, exp := r.cellbuf.Line(y), want.Line(y); !reflect.DeepEqual(got, exp) {
					t.Fatalf("method %d, frame %d, row %d:\n got %q\nwant %q", m, i, y, got.Render(), exp.Render())
				}
			}
		}
	}
}

// TestCursedRenderer_changedRowsWritten: the rows a frame changed reach the
// terminal, and no others, whether all of them changed or a few.
func TestCursedRenderer_changedRowsWritten(t *testing.T) {
	t.Parallel()

	const h = 10
	var out bytes.Buffer
	r := newCursedRenderer(&out, []string{"TERM=xterm-256color"}, 20, h)
	r.start()

	rows := make([]string, h)
	for i, c := range []struct {
		word    string
		changed []int
	}{
		{"zero", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}}, // the first frame
		{"one", []int{0}},
		{"two", []int{3}},
		{"six", []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}},
	} {
		for _, y := range c.changed {
			rows[y] = fmt.Sprintf("%s %d", c.word, y)
		}
		out.Reset()
		v := NewView(strings.Join(rows, "\n"))
		v.AltScreen = true
		r.render(v)
		if _, err := r.flush(false); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(out.String(), c.word); n != len(c.changed) {
			t.Errorf("frame %d: %q written %d times, want %d: %q", i, c.word, n, len(c.changed), out.String())
		}
	}
}

// BenchmarkCursedRenderer_changedRows flushes a 220x55 frame of styled rows:
// two rows changed each time, in the alt screen, without and with a row that
// is never independent, and every row moved by a scroll, in the alt screen
// and inline.
func BenchmarkCursedRenderer_changedRows(b *testing.B) {
	const w, h = 220, 55
	rng := rand.New(rand.NewPCG(1, 2))
	first := strings.Split(rowsFrame(rng, w, h, nil), "\n")

	two, scrolled := make([]string, 16), make([]string, 16)
	rows := slices.Clone(first)
	for i := range two {
		for _, y := range []int{rng.IntN(h), rng.IntN(h)} {
			rows[y] = fmt.Sprintf("\x1b[1m%d\x1b[m %s", i, rows[(y+1)%h])
		}
		two[i] = strings.Join(rows, "\n")
	}
	stuck := make([]string, 16) // two rows change, and a row with an image stays
	rows = slices.Clone(first)
	rows[h-3] = "\x1b_Ga=p,i=1\x1b\\" + rows[h-3]
	for i := range stuck {
		for _, y := range []int{rng.IntN(h - 4), rng.IntN(h - 4)} {
			rows[y] = fmt.Sprintf("\x1b[1m%d\x1b[m %s", i, rows[(y+1)%h])
		}
		stuck[i] = strings.Join(rows, "\n")
	}
	rows = slices.Clone(first)
	for i := range scrolled {
		rows = append(rows[1:], fmt.Sprintf("\x1b[1m%d\x1b[m %s", i, rows[0]))
		scrolled[i] = strings.Join(rows, "\n")
	}

	for _, c := range []struct {
		name   string
		frames []string
		alt    bool
	}{{"two rows", two, true}, {"two rows, an image kept", stuck, true}, {"scroll", scrolled, true}, {"scroll inline", scrolled, false}} {
		b.Run(c.name, func(b *testing.B) {
			r := newCursedRenderer(io.Discard, []string{"TERM=xterm-256color"}, w, h)
			r.start()
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				v := NewView(c.frames[i%len(c.frames)])
				v.AltScreen = c.alt
				r.render(v)
				if _, err := r.flush(false); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}

// TestCursedRenderer_changedRowsOnScreen sends what the renderer writes
// through a terminal emulator, frame after frame, and compares the screen with
// the same frame drawn by a fresh renderer on a reset emulator. The frames are
// those of a program with a header and a footer around a body that scrolls,
// has a row edited or pinned in place, or is replaced, under either width
// method. So rows move while only the changed ones are drawn, and the terminal
// renderer scrolls the screen rather than drawing them again when it can,
// which also moves rows the frame left alone, such as a pinned one: every row
// must still come out right.
func TestCursedRenderer_changedRowsOnScreen(t *testing.T) {
	t.Parallel()

	const w, h = 40, 14
	const body = h - 2
	for _, m := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
		rng := rand.New(rand.NewPCG(3, 4))

		// A row of words, or with a flaw that leaves something open for the
		// next row, but never a cut-off rune: the renderer passes that through
		// as it is, and terminals differ on what it shows.
		row := func(flawed bool) string {
			for {
				r := strings.Split(rowsFrame(rng, w, 1, map[int]bool{0: flawed}), "\n")[0]
				if utf8.ValidString(r) {
					return r
				}
			}
		}
		// The document has blank and repeated rows, which scrolling must
		// tell apart.
		doc := make([]string, 120)
		for i := range doc {
			switch rng.IntN(8) {
			case 0:
				doc[i] = ""
			case 1:
				doc[i] = doc[max(i-1, 0)]
			default:
				doc[i] = row(false)
			}
		}

		term, want := newTestEmulator(w, h), newTestEmulator(w, h)
		t.Cleanup(func() { _, _ = term.Close(), want.Close() })
		r := newCursedRenderer(term, []string{"TERM=xterm-256color"}, w, h)
		r.start()
		r.setWidthMethod(m)

		top, pin, pinned, footer := 0, -1, "", "\x1b[7m status \x1b[m"
		for i := range 1000 {
			switch k := rng.IntN(10); {
			case k < 5: // scroll, mostly by a few rows
				n := rng.IntN(3) + 1
				if rng.IntN(4) == 0 {
					n = rng.IntN(body) + 1
				}
				if rng.IntN(2) == 0 {
					n = -n
				}
				top = min(max(top+n, 0), len(doc)-body)
			case k < 7:
				doc[top+rng.IntN(body)] = row(rng.IntN(4) == 0)
			case k < 8: // pin a row in place while the others scroll, or let it go
				if pin < 0 {
					pin, pinned = rng.IntN(body), "\x1b[44m pinned \x1b[m"+row(false)
				} else {
					pin = -1
				}
			case k < 9:
				footer = fmt.Sprintf("\x1b[7m status %d \x1b[m", i)
			default:
				for y := top; y < top+body; y++ {
					doc[y] = row(false)
				}
			}

			rows := append([]string{"\x1b[1mheader\x1b[m"}, doc[top:top+body]...)
			if pin >= 0 {
				rows[1+pin] = pinned
			}
			v := NewView(strings.Join(append(rows, footer), "\n"))
			v.AltScreen = true
			r.render(v)
			if _, err := r.flush(false); err != nil {
				t.Fatal(err)
			}

			if _, err := io.WriteString(want, ansi.ResetInitialState); err != nil {
				t.Fatal(err)
			}
			fresh := newCursedRenderer(want, []string{"TERM=xterm-256color"}, w, h)
			fresh.start()
			fresh.setWidthMethod(m)
			fresh.render(v)
			if _, err := fresh.flush(false); err != nil {
				t.Fatal(err)
			}
			for y := range h {
				for x := range w {
					if got, exp := emulatorCell(term, x, y), emulatorCell(want, x, y); !got.Equal(&exp) {
						t.Fatalf("method %d, frame %d, cell %d,%d is %+v, want %+v\n got %q\nwant %q",
							m, i, x, y, got, exp, emulatorRow(term, y), emulatorRow(want, y))
					}
				}
			}
		}
	}
}

// rowPieces are what FuzzCursedRenderer_keptRows builds rows of: text and
// sequences that close, and ones that leave something open for the row below.
var rowPieces = []string{
	"plain ", "x", "    ", "\x1b[1mbold\x1b[m ", "\x1b[38;5;196mred\x1b[0m", "世界", "\x1b]8;;https://x.y\x07link\x1b]8;;\x07",
	"😀", "e\u0301", "\x1b[48;2;10;20;30m bg \x1b[m", "────────", "│", "\x1b[m", "\x1b]8;;\x07",
	"\x1b[0;38;2;97;97;97m dim", "\x1b[7mopen", "\x1b]8;;https://x.y\x07open", "\x1b[1", "\x1b]0;title", "\u0301",
}

// FuzzCursedRenderer_keptRows reads its input as a program that scrolls, edits,
// blanks, repeats and brings back rows, shows an image, switches the width
// method, and resizes the alt screen or draws inline frames taller than the
// screen. The renderer keeps the rows it has drawn: every frame has to leave the
// same on a terminal as one that a renderer with nothing kept draws on an empty
// terminal.
func FuzzCursedRenderer_keptRows(f *testing.F) {
	rng := rand.New(rand.NewPCG(1, 2))
	for n := range 60 {
		data := make([]byte, 20+4*n)
		for i := range data {
			data[i] = byte(rng.UintN(256))
		}
		f.Add(data)
	}

	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.NRGBA{R: 200, A: 255})
	img.Set(1, 1, color.NRGBA{G: 90, A: 128})

	f.Fuzz(func(t *testing.T, data []byte) {
		arg := func(n int) int { // the next byte, below n
			if len(data) == 0 {
				return 0
			}
			b := data[0]
			data = data[1:]
			return int(b) % n
		}

		alt := arg(4) > 0
		w, h := 24, 8
		term, want := newTestEmulator(w, h), newTestEmulator(w, h)
		defer func() { _, _ = term.Close(), want.Close() }()
		method := ansi.WcWidth
		start := func(term io.Writer) *cursedRenderer {
			r := newCursedRenderer(term, []string{"TERM=xterm-256color"}, w, h)
			r.setColorProfile(colorprofile.TrueColor)
			r.setImageCaps(imageCaps{protocol: ImageProtocolHalfBlocks})
			r.start()
			r.setWidthMethod(method)
			return r
		}
		kept := start(term)

		rows, before := make([]string, h), []string{"\x1b[1mbefore\x1b[m"}
		var images []Image
		for range 60 {
			if len(data) == 0 {
				break
			}

			a := arg(h)
			b := a + 1 + arg(h-a)
			switch arg(10) {
			case 0: // scroll some rows up
				rows = slices.Concat(rows[:a], rows[a+1:b], []string{rowPieces[arg(len(rowPieces))]}, rows[b:])
			case 1: // scroll them down
				rows = slices.Concat(rows[:a], []string{rowPieces[arg(len(rowPieces))]}, rows[a:b-1], rows[b:])
			case 2: // blank them
				clear(rows[a:b])
			case 3: // make them one row
				for y := a + 1; y < b; y++ {
					rows[y] = rows[a]
				}
			case 4: // bring back an earlier frame, whatever its height
				rows, before = slices.Clone(before), slices.Clone(rows)
			case 5: // show an image, or none
				images = nil
				if a > 0 {
					images = []Image{{Image: img, X: a, Y: a / 2, Width: b, Height: 2}}
				}
			case 6:
				if !alt { // a resized terminal moves the frame, so make that taller than the screen, or not
					rows = append(rows[:h:h], slices.Repeat([]string{"\x1b[4mtail\x1b[m"}, arg(4))...)
					break
				}
				w, h = 4+arg(28), 2+arg(8)
				term.Resize(w, h)
				want.Resize(w, h)
				kept.resize(w, h)
			case 7:
				method = ansi.Method(arg(2))
				kept.setWidthMethod(method)
			default: // edit one
				var row strings.Builder
				for range arg(6) {
					row.WriteString(rowPieces[arg(len(rowPieces))])
				}
				rows[min(a, len(rows)-1)] = row.String()
			}
			rows = append(rows, make([]string, max(h-len(rows), 0))...)

			v := NewView(strings.Join(rows, "\n"))
			v.AltScreen, v.Images = alt, images
			if _, err := io.WriteString(want, ansi.ResetInitialState); err != nil {
				t.Fatal(err)
			}
			for _, r := range []*cursedRenderer{kept, start(want)} {
				r.render(v)
				if _, err := r.flush(false); err != nil {
					t.Fatal(err)
				}
			}
			for y := range h {
				for x := range w {
					if got, exp := emulatorCell(term, x, y), emulatorCell(want, x, y); !got.Equal(&exp) {
						t.Fatalf("cell %d,%d is %+v, want %+v\nframe %q\n got %q\nwant %q", x, y, got, exp, rows, emulatorRow(term, y), emulatorRow(want, y))
					}
				}
			}
		}
	})
}

// newTestEmulator returns a terminal emulator of the given size whose replies
// to queries are read and dropped, so writing a query never blocks. Closing it
// stops the reading.
func newTestEmulator(w, h int) *cvt.Emulator {
	em := cvt.NewEmulator(w, h)
	go func() { _, _ = io.Copy(io.Discard, em) }()
	return em
}

// emulatorCell is the cell at x, y of the emulator's screen, a blank one when
// it has none.
func emulatorCell(em *cvt.Emulator, x, y int) uv.Cell {
	if c := em.CellAt(x, y); c != nil {
		return *c
	}
	return uv.EmptyCell
}

// emulatorRow is the text of row y of the emulator's screen.
func emulatorRow(em *cvt.Emulator, y int) string {
	var b strings.Builder
	for x := range em.Width() {
		b.WriteString(emulatorCell(em, x, y).Content)
	}
	return b.String()
}
