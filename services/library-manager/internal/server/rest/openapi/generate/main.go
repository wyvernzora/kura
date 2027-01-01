// Command generate writes the OpenAPI document the service embeds into
// generated/. Run it through go generate in the parent directory.
package main

import (
	"log"

	"github.com/wyvernzora/kura/services/library-manager/internal/server/rest/openapi"
)

func main() {
	if err := openapi.Generate("openapi.yaml", "generated"); err != nil {
		log.Fatal(err)
	}
}
