// Package locktest helps tests answer the typing challenge.
package locktest

import (
	"bytes"
	"io"
	"strings"
)

// Answer returns an input that types answer(challenge), where challenge is
// the text that lock.RunChallenge has already written to out, the way a user
// reads the screen before typing.
func Answer(out *bytes.Buffer, answer func(challenge string) string) io.Reader {
	return &answerReader{out: out, answer: answer}
}

type answerReader struct {
	out    *bytes.Buffer
	answer func(string) string
	typed  io.Reader
}

func (r *answerReader) Read(p []byte) (int, error) {
	if r.typed == nil {
		_, shown, _ := strings.Cut(r.out.String(), "characters):\n\n")
		shown, _, _ = strings.Cut(shown, "\n\n")
		r.typed = strings.NewReader(r.answer(strings.ReplaceAll(shown, "\n", "")) + "\n")
	}
	return r.typed.Read(p)
}
