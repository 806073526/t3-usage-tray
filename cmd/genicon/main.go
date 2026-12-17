// Command genicon writes the shared T3 Usage icon to an .ico file so the same
// rendering code feeds the tray, window chrome and executable resource.
package main

import (
	"flag"
	"fmt"
	"os"

	"t3usagetray/internal/trayicon"
)

func main() {
	out := flag.String("out", "assets/app.ico", "output .ico path")
	flag.Parse()
	ico := trayicon.EncodeICO(16, 20, 24, 32, 40, 48, 64, 256)
	if err := os.WriteFile(*out, ico, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "genicon: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("genicon: wrote %s (%d bytes)\n", *out, len(ico))
}
