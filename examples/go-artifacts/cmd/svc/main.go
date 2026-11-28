// Command svc prints a request id; "--check" verifies the binary works.
package main

import (
	"fmt"
	"os"

	"example.com/svc/internal/id"
)

func main() {
	v := id.New("req")
	if len(os.Args) > 1 && os.Args[1] == "--check" {
		if !id.Valid("req", v) {
			fmt.Println("invalid id", v)
			os.Exit(1)
		}
		fmt.Println("ok")
		return
	}
	fmt.Println(v)
}
