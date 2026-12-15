// Package lock implements Open Turkey's typing challenge.
//
// How does it work?
//
// To unlock an active, locked block, users must enter a long random string
// exactly, character by character. This adds deliberate effort when they feel
// tempted to open a blocked social network or game.
//
// Why does this help?
//
// The challenge is a psychological speed bump. Anyone with control of the code
// could bypass it. The time spent typing hundreds of random characters offers a
// chance to reconsider and abandon an impulsive unlock, which is the intended
// outcome.
//
// Why use crypto/rand?
//
// The pseudo-random sequence from math/rand is predictable given the seed.
// Someone who knows it could prepare the answer in advance. The crypto/rand
// package draws on operating system randomness, such as /dev/urandom on Linux,
// making the next challenge hard to predict. This is more than the task strictly
// needs, but costs little.
package lock

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"math/big"
	"os"
	"strings"
)

// DefaultLockChars sets a deliberately tedious but achievable challenge of 300
// characters. The design assumes roughly three to five minutes of typing, enough
// time for an impulse to check Instagram to pass.
const DefaultLockChars = 300

// charset mixes lowercase and uppercase letters, digits and symbols. Switching
// between Shift, letters and numbers deliberately slows down typing.
const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%&*"

// GenerateChallenge returns a random string of the requested length. Allocate a
// byte slice, draw a random index from zero up to but excluding the size of the
// character set, then copy the corresponding character into each position.
// Repeat until the slice is full.
//
// For example, with charset = "abc", three draws produce "cab".
//
//	index 2 → charset[2] = 'c'
//	index 0 → charset[0] = 'a'
//	index 1 → charset[1] = 'b'
//
// The actual character set has 69 characters. A default challenge might start
// with "aB3!kZ$m9Q..." and continue to 300 characters.
func GenerateChallenge(length int) (string, error) {
	// Convert the character count to the big.Int used by crypto/rand. Its
	// cryptographic applications can require numbers hundreds of digits long.
	charsetSize := big.NewInt(int64(len(charset)))

	// Allocate a byte slice to hold the generated characters. Go slices can grow
	// dynamically, but this one has a fixed length.
	result := make([]byte, length)

	for i := 0; i < length; i++ {
		// rand.Int(rand.Reader, max) draws an integer from 0 through max-1 using
		// the operating system's random source. Handle failures such as an
		// unavailable random source.
		index, err := rand.Int(rand.Reader, charsetSize)
		if err != nil {
			// Report the position if random number generation fails, even though
			// this is rare.
			return "", fmt.Errorf("could not generate a random character at position %d: %w", i, err)
		}

		// Convert the big.Int to an int64 index into the character set.
		result[i] = charset[index.Int64()]
	}

	// Return the byte slice as a string.
	return string(result), nil
}

// RunChallenge runs the full typing challenge. It calls GenerateChallenge,
// displays the result in 70-character lines and reads one line from standard
// input. An exact match authorizes the unlock and returns true. On a mismatch,
// show where the input differs to help with the next attempt and return false.
func RunChallenge(length int) (bool, error) {
	// Step 1. Generate the challenge.
	challenge, err := GenerateChallenge(length)
	if err != nil {
		return false, fmt.Errorf("could not generate challenge: %w", err)
	}

	// Step 2. Wrap the display at 70 characters so users can follow a long
	// challenge without tracking one 300-character line.
	fmt.Println()
	fmt.Println("=== UNLOCK CHALLENGE ===")
	fmt.Println()
	fmt.Printf("To unlock, type the following text exactly as shown (%d characters):\n", length)
	fmt.Println()
	fmt.Println(formatChallenge(challenge, 70))
	fmt.Println()

	// Step 3. Use bufio.Scanner to read the whole input line. A token reader
	// like fmt.Scan would stop at the first space.
	fmt.Print("Type the text above: ")
	scanner := bufio.NewScanner(os.Stdin)

	// Increase the scanner's default line limit of about 64 KiB to 1 MiB to
	// accommodate long challenges.
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

	// Scan reads one line and returns false on error or end of input.
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return false, fmt.Errorf("could not read input: %w", err)
		}
		// Without an error, a false result means EOF, for example if the
		// terminal was closed or stdin came from /dev/null.
		return false, fmt.Errorf("no text entered")
	}

	// Text returns the line without its trailing newline, so no trimming is
	// necessary.
	input := scanner.Text()

	// Step 4. Check for an exact match first.
	if input == challenge {
		// Step 5. Authorize the unlock.
		fmt.Println()
		fmt.Println("Challenge complete. Unlock authorized.")
		return true, nil
	}

	// Step 6. Locate the first mistake to help with the next attempt.
	fmt.Println()
	fmt.Println("Incorrect text. Unlock denied.")

	// Compare characters up to the length of the shorter string.
	minLen := len(input)
	if len(challenge) < minLen {
		minLen = len(challenge)
	}

	for i := 0; i < minLen; i++ {
		if input[i] != challenge[i] {
			// Count positions from one in the user-facing message.
			fmt.Printf("Mismatch at position %d: expected '%c', got '%c'\n", i+1, challenge[i], input[i])
			return false, nil
		}
	}

	// One string is a prefix of the other. Report how many characters were
	// entered and how many were required.
	if len(input) < len(challenge) {
		fmt.Printf("Too short. You entered %d characters, but the challenge requires %d.\n", len(input), len(challenge))
	} else {
		fmt.Printf("Too long. You entered %d characters, but the challenge requires %d.\n", len(input), len(challenge))
	}

	return false, nil
}

// formatChallenge wraps the displayed challenge at a fixed width. Without
// wrapping, a 300-character string like "aB3!kZ$m9Q..." could run off the edge
// of the terminal. At a width of 70, the output looks like this (lines
// abbreviated).
//
//	aB3!kZ$m9QxY7pL#nW2vR8dF0jH5... (70 characters)
//	tK4gM1sA6bC3eI9oU0wX7yZ2qJ5r... (70 characters)
//	fD8hN4lP0mV6kB1aS3cG9iO5uW7x... (70 characters)
//	...
//	eR2tY4jL6nH8pF0qZ... (remainder)
//
// Shorter lines make it easier to keep one's place on screen while typing.
func formatChallenge(text string, lineWidth int) string {
	// Text that fits on one line needs no wrapping.
	if len(text) <= lineWidth {
		return text
	}

	// A strings.Builder accumulates output in a buffer. Repeated concatenation
	// with s = s + "more" would allocate a new string each time.
	var builder strings.Builder

	for i := 0; i < len(text); i += lineWidth {
		// Clamp the end of the final segment to the length of the text.
		end := i + lineWidth
		if end > len(text) {
			end = len(text)
		}

		// Write the current segment.
		builder.WriteString(text[i:end])

		// Separate segments with newlines without adding a trailing newline.
		if end < len(text) {
			builder.WriteByte('\n')
		}
	}

	return builder.String()
}
