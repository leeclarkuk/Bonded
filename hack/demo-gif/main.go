// Command demo-gif records the README's demo GIF: it runs bonded on the
// demo and draws the real output as a terminal session, the command typed
// out and the report after it.
//
//	go -C hack/demo-gif run . -root ../.. -o ../../docs/demo.gif
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var (
	bg     = color.RGBA{0x1a, 0x1b, 0x26, 0xff}
	bar    = color.RGBA{0x10, 0x11, 0x18, 0xff}
	fg     = color.RGBA{0xc0, 0xca, 0xf5, 0xff}
	dim    = color.RGBA{0x73, 0x7a, 0xa2, 0xff}
	red    = color.RGBA{0xf7, 0x76, 0x8e, 0xff}
	green  = color.RGBA{0x9e, 0xce, 0x6a, 0xff}
	yellow = color.RGBA{0xe0, 0xaf, 0x68, 0xff}
	blue   = color.RGBA{0x7a, 0xa2, 0xf7, 0xff}
	amber  = color.RGBA{0xff, 0xbd, 0x2e, 0xff}
	lime   = color.RGBA{0x28, 0xc8, 0x40, 0xff}
	rose   = color.RGBA{0xff, 0x5f, 0x57, 0xff}
)

const (
	cols    = 116
	size    = 15
	pad     = 22
	barH    = 34
	command = "bonded check -f examples/demo"
)

type span struct {
	text string
	c    color.RGBA
}

func main() {
	root := flag.String("root", ".", "the repository, with bin/bonded built")
	out := flag.String("o", "docs/demo.gif", "where to write the GIF")
	flag.Parse()
	if err := run(*root, *out); err != nil {
		fmt.Fprintln(os.Stderr, "demo-gif:", err)
		os.Exit(1)
	}
}

func run(root, out string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(root, "bin", "bonded"), strings.Fields(command)[1:]...)
	cmd.Dir = root
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 2) {
		return err
	}
	var lines [][]span
	for _, l := range strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n") {
		lines = append(lines, wrap(colour(l))...)
	}

	f, err := opentype.Parse(gomono.TTF)
	if err != nil {
		return err
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return err
	}
	adv := font.MeasureString(face, "M").Ceil()
	lineH := face.Metrics().Height.Ceil() + 3
	w := pad*2 + cols*adv
	h := barH + pad*2 + (len(lines)+2)*lineH

	pal := palette()
	var frames []*image.Paletted
	var delays []int
	prev := (*image.Paletted)(nil)
	shot := func(typed string, output bool, delay int) {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(img, img.Bounds(), &image.Uniform{bg}, image.Point{}, draw.Src)
		chrome(img, w)
		y := barH + pad + face.Metrics().Ascent.Ceil()
		prompt := []span{{"$ ", green}, {typed, fg}}
		if !output {
			prompt = append(prompt, span{"█", dim})
		}
		text(img, face, adv, pad, y, prompt)
		if output {
			for i, l := range lines {
				text(img, face, adv, pad, y+(i+1)*lineH, l)
			}
			text(img, face, adv, pad, y+(len(lines)+1)*lineH, []span{{"$ ", green}, {"█", dim}})
		}
		p := image.NewPaletted(img.Bounds(), pal)
		draw.Draw(p, p.Bounds(), img, image.Point{}, draw.Src)
		frame := p
		if prev != nil {
			r := changed(prev, p)
			if r.Empty() {
				r = image.Rect(0, 0, 1, 1)
			}
			frame = p.SubImage(r).(*image.Paletted)
		}
		frames = append(frames, frame)
		delays = append(delays, delay)
		prev = p
	}
	shot("", false, 80)
	for i := 1; i <= len(command); i++ {
		shot(command[:i], false, 6)
	}
	shot(command, false, 50)
	shot(command, true, 1200)

	disposal := make([]byte, len(frames))
	for i := range disposal {
		disposal[i] = gif.DisposalNone
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: frames, Delay: delays, Disposal: disposal, Config: image.Config{ColorModel: pal, Width: w, Height: h}}); err != nil {
		return err
	}
	return os.WriteFile(out, buf.Bytes(), 0o644)
}

// colour picks out the parts of a report line: the verdict, the finding's
// kind, and the path, which is dimmed.
func colour(l string) []span {
	switch {
	case strings.HasPrefix(l, "✗"):
		return []span{{"✗", red}, {l[len("✗"):], fg}}
	case strings.HasPrefix(l, "✓"):
		return []span{{"✓", green}, {l[len("✓"):], fg}}
	}
	t := strings.TrimLeft(l, " ")
	indent := l[:len(l)-len(t)]
	for _, k := range []struct {
		word string
		c    color.RGBA
	}{{"Egress", red}, {"Unresolved", yellow}, {"OpenEgress", yellow}, {"Excepted", blue}} {
		if strings.HasPrefix(t, k.word+" ") {
			return []span{{indent, fg}, {k.word, k.c}, {t[len(k.word):], fg}}
		}
	}
	if strings.HasPrefix(t, "via ") || strings.HasPrefix(t, "at ") {
		return []span{{indent, fg}, {t, dim}}
	}
	return []span{{l, fg}}
}

// wrap breaks a line at cols, on spaces where it can, and indents what
// follows under the text it continues.
func wrap(line []span) [][]span {
	type cell struct {
		r rune
		c color.RGBA
	}
	var cells []cell
	for _, s := range line {
		for _, r := range s.text {
			cells = append(cells, cell{r, s.c})
		}
	}
	indent := 0
	for indent < len(cells) && cells[indent].r == ' ' {
		indent++
	}
	if t := string(runes(cells[indent:], func(c cell) rune { return c.r })); strings.HasPrefix(t, "via ") || strings.HasPrefix(t, "at ") {
		indent += 4
	}
	var out [][]span
	for first := true; len(cells) > 0; first = false {
		width := cols
		var lead []cell
		if !first {
			lead = make([]cell, indent)
			for i := range lead {
				lead[i] = cell{' ', fg}
			}
			width -= indent
		}
		n := len(cells)
		if n > width {
			n = width
			for i := width; i > width/2; i-- {
				if cells[i].r == ' ' {
					n = i
					break
				}
			}
		}
		row := make([]cell, 0, len(lead)+n)
		row = append(append(row, lead...), cells[:n]...)
		cells = cells[n:]
		for len(cells) > 0 && cells[0].r == ' ' {
			cells = cells[1:]
		}
		var spans []span
		for _, c := range row {
			if len(spans) > 0 && spans[len(spans)-1].c == c.c {
				spans[len(spans)-1].text += string(c.r)
			} else {
				spans = append(spans, span{string(c.r), c.c})
			}
		}
		out = append(out, spans)
	}
	return out
}

func runes[T any](in []T, f func(T) rune) []rune {
	out := make([]rune, len(in))
	for i, v := range in {
		out[i] = f(v)
	}
	return out
}

// text draws spans on a grid, one cell per rune. Go Mono has no check or
// cross, so those are drawn as strokes.
func text(img *image.RGBA, face font.Face, adv, x, y int, spans []span) {
	col := 0
	for _, s := range spans {
		for _, r := range s.text {
			cx := x + col*adv
			switch r {
			case '✓':
				stroke(img, cx+1, y-5, cx+4, y-1, s.c)
				stroke(img, cx+4, y-1, cx+adv, y-11, s.c)
			case '✗':
				stroke(img, cx+1, y-11, cx+adv-1, y-1, s.c)
				stroke(img, cx+adv-1, y-11, cx+1, y-1, s.c)
			case '█':
				draw.Draw(img, image.Rect(cx, y-12, cx+adv-1, y+3), &image.Uniform{s.c}, image.Point{}, draw.Src)
			default:
				d := font.Drawer{Dst: img, Src: &image.Uniform{s.c}, Face: face, Dot: fixed.P(cx, y)}
				d.DrawString(string(r))
			}
			col++
		}
	}
}

// stroke draws a line two pixels thick.
func stroke(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	steps := max(abs(x1-x0), abs(y1-y0)) * 2
	for i := 0; i <= steps; i++ {
		x := x0 + (x1-x0)*i/steps
		y := y0 + (y1-y0)*i/steps
		for dx := 0; dx < 2; dx++ {
			for dy := 0; dy < 2; dy++ {
				img.SetRGBA(x+dx, y+dy, c)
			}
		}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// chrome draws a window's title bar.
func chrome(img *image.RGBA, w int) {
	draw.Draw(img, image.Rect(0, 0, w, barH), &image.Uniform{bar}, image.Point{}, draw.Src)
	for i, c := range []color.RGBA{rose, amber, lime} {
		cx, cy := 20+i*20, barH/2
		for x := -6; x <= 6; x++ {
			for y := -6; y <= 6; y++ {
				if x*x+y*y <= 36 {
					img.SetRGBA(cx+x, cy+y, c)
				}
			}
		}
	}
}

// palette holds the background and each colour blended into it, for
// antialiased text.
func palette() color.Palette {
	pal := color.Palette{bg, bar}
	for _, c := range []color.RGBA{fg, dim, red, green, yellow, blue, amber, lime, rose} {
		for i := 1; i <= 16; i++ {
			pal = append(pal, mix(bg, c, i, 16))
			if i <= 6 {
				pal = append(pal, mix(bar, c, i, 6))
			}
		}
	}
	return pal
}

func mix(a, b color.RGBA, n, d int) color.RGBA {
	m := func(x, y uint8) uint8 { return uint8((int(x)*(d-n) + int(y)*n) / d) }
	return color.RGBA{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B), 0xff}
}

// changed returns the smallest rectangle holding every pixel that differs.
func changed(a, b *image.Paletted) image.Rectangle {
	r := image.Rectangle{}
	bd := b.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			if a.ColorIndexAt(x, y) != b.ColorIndexAt(x, y) {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}
