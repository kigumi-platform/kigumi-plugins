// Command permission-rbac is a kigumi plugin providing permission.v1 from
// role, role binding and policy documents. The HTTP server arrives in a later
// task; for now the package holds the policy model and file loading.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "permission-rbac: server not implemented yet")
	os.Exit(1)
}
