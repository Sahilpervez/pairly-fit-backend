// Command emailpreview renders the OTP email HTML to a file for visual review.
// Usage: go run ./cmd/emailpreview <out.html> [code]
package main

import (
	"fmt"
	"os"

	"github.com/pairly/fit-backend/internal/email"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: emailpreview <out.html> [code]")
		os.Exit(2)
	}
	code := "428913"
	if len(os.Args) >= 3 {
		code = os.Args[2]
	}
	html, err := email.RenderOTPHTML(code)
	if err != nil {
		fmt.Fprintln(os.Stderr, "render error:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Args[1], []byte(html), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write error:", err)
		os.Exit(1)
	}
	fmt.Println("wrote", os.Args[1])
}
