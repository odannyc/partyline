package models

import (
	"strings"
	"testing"
)

func TestHomeNumberValid(t *testing.T) {
	tests := []struct {
		name string
		n    HomeNumber
		want bool
	}{
		{name: "below minimum", n: 9999, want: false},
		{name: "exactly minimum", n: MinHomeNumber, want: true},
		{name: "above minimum", n: 54321, want: true},
		{name: "zero", n: 0, want: false},
		{name: "negative", n: -1, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.n.Valid(); got != tt.want {
				t.Fatalf("HomeNumber(%d).Valid() = %v, want %v", tt.n, got, tt.want)
			}
		})
	}
}

func TestNormalizeMemberName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain name unchanged", in: "Alice", want: "Alice"},
		{name: "trims surrounding spaces", in: "  Alice  ", want: "Alice"},
		{name: "trims tabs and newlines", in: "\t Bob \n", want: "Bob"},
		{name: "preserves inner spaces", in: "  Mary Jane  ", want: "Mary Jane"},
		{name: "empty stays empty", in: "", want: ""},
		{name: "whitespace only collapses to empty", in: "   \t\n ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeMemberName(tt.in); got != tt.want {
				t.Fatalf("NormalizeMemberName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidMemberName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "freeform name is valid", in: "Alice", want: true},
		{name: "name needing trim is valid", in: "  Bob  ", want: true},
		{name: "name with inner spaces is valid", in: "Mary Jane", want: true},
		{name: "empty is invalid", in: "", want: false},
		{name: "whitespace only is invalid", in: "   ", want: false},
		{name: "tabs and newlines only are invalid", in: "\t\n", want: false},
		{name: "single character is valid (lower bound)", in: "A", want: true},
		{name: "exactly 100 characters is valid (upper bound)", in: strings.Repeat("a", MaxMemberNameLen), want: true},
		{name: "101 characters is invalid (over upper bound)", in: strings.Repeat("a", MaxMemberNameLen+1), want: false},
		{
			name: "trims down to 100 and is valid",
			// 100 content chars wrapped in whitespace: normalization trims to 100.
			in:   "  " + strings.Repeat("a", MaxMemberNameLen) + "  ",
			want: true,
		},
		{
			// 100 multi-byte runes (each 'é' is 2 UTF-8 bytes = 200 bytes) is
			// valid: the bound counts runes, not bytes. A byte-based check would
			// wrongly reject this.
			name: "100 multi-byte runes is valid (rune-counted, not byte-counted)",
			in:   strings.Repeat("é", MaxMemberNameLen),
			want: true,
		},
		{
			// 101 multi-byte runes crosses the rune bound and is rejected.
			name: "101 multi-byte runes is invalid",
			in:   strings.Repeat("é", MaxMemberNameLen+1),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidMemberName(tt.in); got != tt.want {
				t.Fatalf("ValidMemberName(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// TestValidHomeName pins the PR-G7 home name bound: 1..50 runes after trimming.
func TestValidHomeName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "plain name is valid", in: "The Addams", want: true},
		{name: "single character is valid (lower bound)", in: "A", want: true},
		{name: "empty is invalid", in: "", want: false},
		{name: "whitespace only is invalid", in: " \t\n", want: false},
		{name: "exactly 50 characters is valid (upper bound)", in: strings.Repeat("a", MaxHomeNameLen), want: true},
		{name: "51 characters is invalid", in: strings.Repeat("a", MaxHomeNameLen+1), want: false},
		{name: "trims down to 50 and is valid", in: "  " + strings.Repeat("a", MaxHomeNameLen) + "  ", want: true},
		{name: "50 multi-byte runes is valid (rune-counted)", in: strings.Repeat("é", MaxHomeNameLen), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidHomeName(tt.in); got != tt.want {
				t.Fatalf("ValidHomeName(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestLineStateValid(t *testing.T) {
	tests := []struct {
		name string
		s    LineState
		want bool
	}{
		{name: "idle", s: StateIdle, want: true},
		{name: "ringing", s: StateRinging, want: true},
		{name: "dialing", s: StateDialing, want: true},
		{name: "active", s: StateActive, want: true},
		{name: "busy", s: StateBusy, want: true},
		{name: "empty", s: LineState(""), want: false},
		{name: "unknown", s: LineState("Hungup"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.s.Valid(); got != tt.want {
				t.Fatalf("LineState(%q).Valid() = %v, want %v", tt.s, got, tt.want)
			}
		})
	}
}

func TestNormalizeGreetingContentType(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "bare type lowercased", in: "Audio/WEBM", want: "audio/webm"},
		{name: "strips codec parameter", in: "audio/webm;codecs=opus", want: "audio/webm"},
		{name: "strips parameter with spaces", in: "audio/ogg; codecs=vorbis", want: "audio/ogg"},
		{name: "trims surrounding whitespace", in: "  audio/mp4  ", want: "audio/mp4"},
		{name: "empty stays empty", in: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NormalizeGreetingContentType(tt.in); got != tt.want {
				t.Fatalf("NormalizeGreetingContentType(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidGreetingContentType(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "webm with codec is valid", in: "audio/webm;codecs=opus", want: true},
		{name: "ogg is valid", in: "audio/ogg", want: true},
		{name: "mp4 is valid", in: "audio/mp4", want: true},
		{name: "mpeg is valid", in: "audio/mpeg", want: true},
		{name: "wav is valid", in: "audio/wav", want: true},
		{name: "uppercase is valid", in: "AUDIO/WEBM", want: true},
		{name: "video rejected", in: "video/webm", want: false},
		{name: "json rejected", in: "application/json", want: false},
		{name: "empty rejected", in: "", want: false},
		{name: "unknown audio subtype rejected", in: "audio/flac", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidGreetingContentType(tt.in); got != tt.want {
				t.Fatalf("ValidGreetingContentType(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestValidGreetingSize(t *testing.T) {
	tests := []struct {
		name string
		size int64
		want bool
	}{
		{name: "one byte is valid", size: 1, want: true},
		{name: "mid-range is valid", size: 1024, want: true},
		{name: "exactly the limit is valid", size: MaxGreetingBytes, want: true},
		{name: "zero is invalid", size: 0, want: false},
		{name: "negative is invalid", size: -1, want: false},
		{name: "over the limit is invalid", size: MaxGreetingBytes + 1, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidGreetingSize(tt.size); got != tt.want {
				t.Fatalf("ValidGreetingSize(%d) = %v, want %v", tt.size, got, tt.want)
			}
		})
	}
}
