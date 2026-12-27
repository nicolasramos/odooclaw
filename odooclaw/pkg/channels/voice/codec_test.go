package voice

import (
	"math"
	"testing"
)

// TestULawDecodeKnownVectors pins the decoder against G.711 reference values
// (cross-checked with Python's audioop.ulaw2lin for all 256 codes):
// 0xFF is silence, 0x80 is near-full-scale positive, 0x00 near-full-scale
// negative.
func TestULawDecodeKnownVectors(t *testing.T) {
	cases := []struct {
		code byte
		want int16
	}{
		{0xFF, 0},
		{0x7F, 0}, // negative zero decodes to 0
		{0x80, 32124},
		{0x00, -32124},
		{0x90, 15996},
	}
	for _, tc := range cases {
		got := ULawToPCM([]byte{tc.code})
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("ULawToPCM(%#02x) = %v, want [%d]", tc.code, got, tc.want)
		}
	}
}

func TestULawRoundTrip(t *testing.T) {
	samples := []int16{0, 1, -1, 100, -100, 1000, -1000, 8000, -8000, 16000, -16000, 32767, -32768}
	for _, s := range samples {
		encoded := PCMToULaw([]int16{s})
		if len(encoded) != 1 {
			t.Fatalf("PCMToULaw(%d) produced %d bytes, want 1", s, len(encoded))
		}
		decoded := ULawToPCM(encoded)
		err := int(math.Abs(float64(decoded[0] - s)))
		// G.711 mu-law quantization error on 16-bit samples stays below one
		// top-segment step (2^10); anything larger means a broken codec.
		if err > 1024 {
			t.Errorf("roundtrip(%d) = %d (error %d > 1024)", s, decoded[0], err)
		}
	}
}

func TestULawSilenceEncodesTo0xFF(t *testing.T) {
	if got := PCMToULaw([]int16{0, 0, 0}); len(got) != 3 || got[0] != 0xFF {
		t.Errorf("PCMToULaw(zeroes) = %#v, want 0xFF bytes", got)
	}
}

func TestULawEmptyInput(t *testing.T) {
	if got := ULawToPCM(nil); len(got) != 0 {
		t.Errorf("ULawToPCM(nil) = %v, want empty", got)
	}
	if got := PCMToULaw(nil); len(got) != 0 {
		t.Errorf("PCMToULaw(nil) = %v, want empty", got)
	}
}

func TestResampleUp8kTo16k(t *testing.T) {
	// Ramp 0..799 at 8 kHz -> 1600 samples at 16 kHz.
	src := make([]int16, 800)
	for i := range src {
		src[i] = int16(i * 4)
	}
	dst := Resample(src, 8000, 16000)
	if len(dst) != 1600 {
		t.Fatalf("len(Resample(800, 8k->16k)) = %d, want 1600", len(dst))
	}
	// Linear interpolation must reproduce the ramp within one source step.
	for _, i := range []int{0, 100, 500, 1598, 1599} {
		want := float64(src[i/2]) // approximate source index
		if math.Abs(float64(dst[i])-want) > 8 {
			t.Errorf("dst[%d] = %d, want about %v", i, dst[i], want)
		}
	}
}

func TestResampleDown24kTo8k(t *testing.T) {
	// Constant signal must survive box decimation unchanged.
	src := make([]int16, 240)
	for i := range src {
		src[i] = 5000
	}
	dst := Resample(src, 24000, 8000)
	if len(dst) != 80 {
		t.Fatalf("len(Resample(240, 24k->8k)) = %d, want 80", len(dst))
	}
	for i, v := range dst {
		if v != 5000 {
			t.Fatalf("dst[%d] = %d, want 5000 (constant signal)", i, v)
		}
	}
}

func TestResampleDown16kTo8k(t *testing.T) {
	src := []int16{1000, 3000, -1000, -3000}
	dst := Resample(src, 16000, 8000)
	if len(dst) != 2 {
		t.Fatalf("len = %d, want 2", len(dst))
	}
	if dst[0] != 2000 || dst[1] != -2000 {
		t.Errorf("dst = %v, want [2000 -2000] (box averages)", dst)
	}
}

func TestResampleSameRateIsIdentity(t *testing.T) {
	src := []int16{1, 2, 3}
	dst := Resample(src, 8000, 8000)
	if len(dst) != len(src) {
		t.Fatalf("len = %d, want %d", len(dst), len(src))
	}
	for i := range src {
		if dst[i] != src[i] {
			t.Fatalf("dst[%d] = %d, want %d", i, dst[i], src[i])
		}
	}
}

func TestResampleEmpty(t *testing.T) {
	if got := Resample(nil, 8000, 16000); len(got) != 0 {
		t.Errorf("Resample(nil) = %v, want empty", got)
	}
}
