package lock

import (
	"bytes"
	"strings"
	"testing"

	"github.com/brunodcdo/open-turkey/internal/lock/locktest"
)

func TestValidateLength(t *testing.T) {
	for _, n := range []int{MinLockChars, DefaultLockChars, MaxLockChars} {
		if err := ValidateLength(n); err != nil {
			t.Errorf("ValidateLength(%d): %v", n, err)
		}
	}
	for _, n := range []int{-1 << 62, -1, 0, MaxLockChars + 1, 1 << 40} {
		if err := ValidateLength(n); err == nil {
			t.Errorf("ValidateLength(%d) accepted an invalid length", n)
		}
	}
}

func TestUsableLength(t *testing.T) {
	for saved, want := range map[int]int{
		-1 << 62:         DefaultLockChars,
		-5:               DefaultLockChars,
		0:                DefaultLockChars,
		MinLockChars:     MinLockChars,
		DefaultLockChars: DefaultLockChars,
		MaxLockChars:     MaxLockChars,
		MaxLockChars + 1: MaxLockChars,
		1 << 40:          MaxLockChars,
	} {
		if got := UsableLength(saved); got != want {
			t.Errorf("UsableLength(%d) = %d, want %d", saved, got, want)
		}
	}
}

func TestGenerateChallenge(t *testing.T) {
	for _, n := range []int{MinLockChars, MaxLockChars} {
		challenge, err := GenerateChallenge(n)
		if err != nil {
			t.Fatalf("GenerateChallenge(%d): %v", n, err)
		}
		if len(challenge) != n {
			t.Errorf("GenerateChallenge(%d) returned %d characters", n, len(challenge))
		}
		if i := strings.IndexFunc(challenge, func(r rune) bool { return !strings.ContainsRune(charset, r) }); i >= 0 {
			t.Errorf("character %q is outside the charset", challenge[i])
		}
	}
	for _, n := range []int{-1, 0, MaxLockChars + 1, 1 << 40} {
		if challenge, err := GenerateChallenge(n); err == nil {
			t.Errorf("GenerateChallenge(%d) returned %d characters without an error", n, len(challenge))
		}
	}
}

func TestRunChallenge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		length  int
		answer  func(string) string
		success bool
		message string
	}{
		{"exact", 150, func(c string) string { return c }, true, "Unlock authorized"},
		{"shortest", MinLockChars, func(c string) string { return c }, true, "Unlock authorized"},
		{"longest", MaxLockChars, func(c string) string { return c }, true, "Unlock authorized"},
		{"typo", 150, func(c string) string { return c[:9] + " " + c[10:] }, false, "Mismatch at position 10"},
		{"too short", 150, func(c string) string { return c[:149] }, false, "Too short"},
		{"too long", 150, func(c string) string { return c + "x" }, false, "Too long"},
		{"empty line", MinLockChars, func(string) string { return "" }, false, "Too short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			success, err := RunChallenge(tc.length, locktest.Answer(&out, tc.answer), &out)
			if err != nil {
				t.Fatal(err)
			}
			if success != tc.success || !strings.Contains(out.String(), tc.message) {
				t.Errorf("got %v with output:\n%s", success, out.String())
			}
		})
	}
}

func TestRunChallengeRejectsInvalidLength(t *testing.T) {
	var out bytes.Buffer
	if success, err := RunChallenge(0, strings.NewReader("\n"), &out); err == nil || success {
		t.Errorf("RunChallenge(0) = %v, %v", success, err)
	}
}

func TestRunChallengeWithoutInput(t *testing.T) {
	var out bytes.Buffer
	if success, err := RunChallenge(DefaultLockChars, strings.NewReader(""), &out); err == nil || success {
		t.Errorf("RunChallenge without input = %v, %v", success, err)
	}
}
