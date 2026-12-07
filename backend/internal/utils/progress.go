package utils

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ProgressUnit uint8

const (
	ProgressUnitItems ProgressUnit = iota
	ProgressUnitBytes
)

type ProgressBar struct {
	mu           sync.Mutex
	label        string
	total        int64
	current      int64
	unit         ProgressUnit
	start        time.Time
	lastRender   time.Time
	lastPctStep  int
	finished     bool
	width        int
	spinnerIndex int
}

var spinnerFrames = []string{"|", "/", "-", "\\"}

func NewProgressBar(label string, total int64, unit ProgressUnit) *ProgressBar {
	now := time.Now()
	return &ProgressBar{
		label:       label,
		total:       total,
		unit:        unit,
		start:       now,
		lastRender:  now,
		lastPctStep: 0,
		width:       24,
	}
}

func (p *ProgressBar) SetTotal(total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.total = total
}

func (p *ProgressBar) Add(delta int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.current += delta
	p.renderLocked(false)
}

func (p *ProgressBar) Set(current int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.current = current
	p.renderLocked(false)
}

func (p *ProgressBar) Finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	if p.total > 0 && p.current < p.total {
		p.current = p.total
	}
	p.renderLocked(true)
}

func (p *ProgressBar) renderLocked(force bool) {
	now := time.Now()
	if !force {
		sinceLast := now.Sub(p.lastRender)
		if p.total > 0 {
			pct := int((p.current * 100) / p.total)
			if pct >= 100 {
				return
			}
			pctStep := pct / 10
			newStep := pctStep > p.lastPctStep && sinceLast >= 800*time.Millisecond
			slowTick := sinceLast >= 3*time.Second
			if !newStep && !slowTick {
				return
			}
			if pctStep > p.lastPctStep {
				p.lastPctStep = pctStep
			}
		} else {
			if sinceLast < 2500*time.Millisecond {
				return
			}
		}
	}
	p.lastRender = now

	elapsed := now.Sub(p.start)
	secs := elapsed.Seconds()
	if secs < 0.001 {
		secs = 0.001
	}

	var line string
	if p.total > 0 {
		pct := float64(p.current) * 100.0 / float64(p.total)
		if pct > 100 {
			pct = 100
		}
		filled := int(pct * float64(p.width) / 100.0)
		if filled > p.width {
			filled = p.width
		}
		bar := strings.Repeat("#", filled) + strings.Repeat("-", p.width-filled)
		rate := float64(p.current) / secs
		if force {
			line = fmt.Sprintf("  %s [%s] 100%% (%s in %s)",
				p.label, bar, p.formatValue(p.current), elapsed.Round(100*time.Millisecond))
		} else {
			line = fmt.Sprintf("  %s [%s] %3.0f%% (%s / %s, %s/s)",
				p.label, bar, pct, p.formatValue(p.current), p.formatValue(p.total), p.formatValue(int64(rate)))
		}
	} else {
		spin := spinnerFrames[p.spinnerIndex%len(spinnerFrames)]
		p.spinnerIndex++
		rate := float64(p.current) / secs
		if force {
			line = fmt.Sprintf("  %s [%s] 100%% (%s in %s)",
				p.label, strings.Repeat("#", p.width), p.formatValue(p.current), elapsed.Round(100*time.Millisecond))
		} else {
			line = fmt.Sprintf("  %s [%s] %s (%s/s, %s)",
				p.label, spin, p.formatValue(p.current), p.formatValue(int64(rate)), elapsed.Round(time.Second))
		}
	}

	fmt.Println(line)
}

func (p *ProgressBar) formatValue(v int64) string {
	if p.unit == ProgressUnitBytes {
		return FormatBytes(v)
	}
	return FormatCount(v)
}

func FormatBytes(b int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case b >= gib:
		return fmt.Sprintf("%.2f GiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.1f MiB", float64(b)/float64(mib))
	case b >= kib:
		return fmt.Sprintf("%.1f KiB", float64(b)/float64(kib))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func FormatCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}

type ProgressReader struct {
	R   io.Reader
	Bar *ProgressBar
}

func (pr *ProgressReader) Read(p []byte) (int, error) {
	n, err := pr.R.Read(p)
	if n > 0 && pr.Bar != nil {
		pr.Bar.Add(int64(n))
	}
	return n, err
}

type ProgressWriter struct {
	W   io.Writer
	Bar *ProgressBar
}

func (pw *ProgressWriter) Write(p []byte) (int, error) {
	n, err := pw.W.Write(p)
	if n > 0 && pw.Bar != nil {
		pw.Bar.Add(int64(n))
	}
	return n, err
}
