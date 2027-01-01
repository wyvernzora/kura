// Command generate writes the OpenAPI document the service embeds into
// generated/. Run it through go generate in the parent directory.
//
// With -full it writes the full contract to standard output instead, which is
// the input of the generated Go wire types.
package main

import (
	"flag"
	"log"
	"os"

	"github.com/wyvernzora/kura/services/library-manager/internal/server/rest/openapi"
)

func main() {
	full := flag.Bool("full", false, "write the full contract to standard output")
	flag.Parse()
	if *full {
		document, err := openapi.Bundle("openapi.yaml", false)
		if err != nil {
			log.Fatal(err)
		}
		if _, err := os.Stdout.Write(document); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := openapi.Generate("openapi.yaml", "generated"); err != nil {
		log.Fatal(err)
	}
}
