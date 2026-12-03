package spinner

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type shade int

const (
	shadeBright shade = iota
	shadeBrand
	shadeMuted
)

type frame struct {
	left, right           string
	leftShade, rightShade shade
}

var frames = []frame{
	{"▀", "▄", shadeBright, shadeBrand},
	{"▀", "▀", shadeBrand, shadeBright},
	{"▀", "▀", shadeMuted, shadeBrand},
	{"▄", "▀", shadeMuted, shadeBright},
	{"▄", "▀", shadeBright, shadeBrand},
	{"▄", "▄", shadeBrand, shadeBright},
	{"▄", "▄", shadeMuted, shadeBrand},
	{"▀", "▄", shadeMuted, shadeBright},
}

const interval = 100 * time.Millisecond

type Spinner struct {
	w io.Writer
	p style.Palette

	mu     sync.Mutex
	text   string
	stop   chan struct{}
	done   chan struct{}
	redraw chan struct{}
	active bool
}

func New(w io.Writer) *Spinner {
	if !style.Terminal(w) {
		return &Spinner{}
	}
	return &Spinner{w: w, p: style.For(w)}
}

func (s *Spinner) Start(text string) {
	if s.w == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text = text
	if s.active {
		select {
		case s.redraw <- struct{}{}:
		default:
		}
		return
	}
	s.active = true
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	s.redraw = make(chan struct{}, 1)
	go s.run(s.stop, s.done, s.redraw)
}

func (s *Spinner) Stop() {
	if s.w == nil {
		return
	}
	s.mu.Lock()
	if !s.active {
		s.mu.Unlock()
		return
	}
	s.active = false
	close(s.stop)
	done := s.done
	s.mu.Unlock()
	<-done
	fmt.Fprint(s.w, "\r\x1b[2K")
}

func (s *Spinner) run(stop, done, redraw chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	i := 0
	s.draw(i)
	for {
		select {
		case <-stop:
			return
		case <-redraw:
			s.draw(i)
		case <-ticker.C:
			i++
			s.draw(i)
		}
	}
}

func (s *Spinner) draw(i int) {
	s.mu.Lock()
	text := s.text
	s.mu.Unlock()
	f := frames[i%len(frames)]
	mark := s.paint(f.left, f.leftShade) + s.paint(f.right, f.rightShade)
	fmt.Fprintf(s.w, "\r\x1b[2K  %s  %s", mark, s.p.Dim(text))
}

func (s *Spinner) paint(glyph string, sh shade) string {
	switch sh {
	case shadeBright:
		return s.p.BrandBright(glyph)
	case shadeMuted:
		return s.p.BrandMuted(glyph)
	default:
		return s.p.Brand(glyph)
	}
}
