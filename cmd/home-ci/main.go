// Command home-ci runs the GitHub Actions jobs of your repositories on your own
// computers, each in a new VM that is deleted after the job (README.md).
package main

import (
	"os"

	"github.com/cjbarth/home-ci/internal/homeci"
)

func main() {
	os.Exit(homeci.Main(os.Args[1:]))
}
