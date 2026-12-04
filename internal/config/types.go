package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Duration is a time.Duration written as Go writes durations: 10s, 2m, 1h30m.
type Duration time.Duration

// UnmarshalYAML reads a duration such as 10s. It uses the function form, which keeps the decoder strict.
func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("%q isn't a duration such as 10s or 2m", s)
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes the duration as Go writes it.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

func (d Duration) String() string { return time.Duration(d).String() }

// D returns the duration as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Dur returns a pointer to a Duration, for defaults.
func Dur(d time.Duration) *Duration { v := Duration(d); return &v }

// ByteSize is a number of bytes, written as 32MiB, 64KiB, 1GB or a plain number.
type ByteSize int64

var byteUnits = []struct {
	suffix string
	factor int64
}{
	{"KiB", 1 << 10},
	{"MiB", 1 << 20},
	{"GiB", 1 << 30},
	{"KB", 1000},
	{"MB", 1000 * 1000},
	{"GB", 1000 * 1000 * 1000},
	{"K", 1 << 10},
	{"M", 1 << 20},
	{"G", 1 << 30},
	{"B", 1},
}

// ParseByteSize reads a size such as 32MiB.
func ParseByteSize(s string) (ByteSize, error) {
	t := strings.TrimSpace(s)
	for _, u := range byteUnits {
		if num, ok := strings.CutSuffix(t, u.suffix); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
			if err != nil || n < 0 || n*float64(u.factor) > math.MaxInt64 {
				break
			}
			return ByteSize(n * float64(u.factor)), nil
		}
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q isn't a size such as 64KiB or 32MiB", s)
	}
	return ByteSize(n), nil
}

// UnmarshalYAML reads a size such as 32MiB, or a plain number of bytes.
func (b *ByteSize) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	v, err := ParseByteSize(s)
	if err != nil {
		return err
	}
	*b = v
	return nil
}

// MarshalYAML writes the size in the largest binary unit that divides it.
func (b ByteSize) MarshalYAML() (any, error) { return b.String(), nil }

func (b ByteSize) String() string {
	for _, u := range []struct {
		suffix string
		factor int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if b != 0 && int64(b)%u.factor == 0 {
			return fmt.Sprintf("%d%s", int64(b)/u.factor, u.suffix)
		}
	}
	return strconv.FormatInt(int64(b), 10)
}

// Size returns a pointer to a ByteSize, for defaults.
func Size(n int64) *ByteSize { v := ByteSize(n); return &v }

// CaptureMode is a content capture mode from OpenTelemetry's GenAI conventions.
type CaptureMode string

// The capture modes. The empty mode means "inherit" in the per-backend and per-client settings.
const (
	NoContent    CaptureMode = "NO_CONTENT"
	SpanOnly     CaptureMode = "SPAN_ONLY"
	EventOnly    CaptureMode = "EVENT_ONLY"
	SpanAndEvent CaptureMode = "SPAN_AND_EVENT"
)

// CaptureModes lists the modes, as the docs and error messages name them.
var CaptureModes = []CaptureMode{NoContent, SpanOnly, EventOnly, SpanAndEvent}

// ParseCaptureMode reads a mode in any case; the conventions ask for case-insensitive parsing.
func ParseCaptureMode(s string) (CaptureMode, error) {
	m := CaptureMode(strings.ToUpper(strings.TrimSpace(s)))
	for _, known := range CaptureModes {
		if m == known {
			return m, nil
		}
	}
	return "", fmt.Errorf("unknown capture mode %q (want one of NO_CONTENT, SPAN_ONLY, EVENT_ONLY, SPAN_AND_EVENT)", s)
}

// Spans reports whether the mode records content on spans.
func (m CaptureMode) Spans() bool { return m == SpanOnly || m == SpanAndEvent }

// Events reports whether the mode records content on events.
func (m CaptureMode) Events() bool { return m == EventOnly || m == SpanAndEvent }

// Any reports whether the mode records content anywhere.
func (m CaptureMode) Any() bool { return m.Spans() || m.Events() }

func ptr[T any](v T) *T { return &v }
