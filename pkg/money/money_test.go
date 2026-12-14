package money

import "testing"

func TestParse(t *testing.T) {
	tests := []struct {
		in      string
		want    int64
		wantErr bool
	}{
		{"1500", 150000, false},
		{"1500.5", 150050, false},
		{"1500,50", 150050, false},
		{"1 500,00", 150000, false},
		{"1 500.25", 150025, false},
		{"-250.10", -25010, false},
		{"+3", 300, false},
		{".5", 50, false},
		{"0.01", 1, false},
		{"", 0, true},
		{"abc", 0, true},
		{"1.234", 0, true},
		{"1.", 0, true},
		{"1e5", 0, true},
		{"99999999999999", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := Parse(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("Parse(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestFromFloatAndFormat(t *testing.T) {
	tests := []struct {
		f    float64
		want int64
		str  string
	}{
		{1500.5, 150050, "1500.50"},
		{0.1 + 0.2, 30, "0.30"},
		{19.99, 1999, "19.99"},
		{-5, -500, "-5.00"},
	}
	for _, tt := range tests {
		got, err := FromFloat(tt.f)
		if err != nil || got != tt.want {
			t.Fatalf("FromFloat(%v) = %d, %v; want %d", tt.f, got, err, tt.want)
		}
		if s := Format(got); s != tt.str {
			t.Fatalf("Format(%d) = %q, want %q", got, s, tt.str)
		}
	}
}
