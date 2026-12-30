package checker

import "fmt"

const removedTransactions = "transactions were removed: keep the values that change together in one ref and change them with 'ref-modify'"

// removedNames says what to use instead of names the library does not have,
// most of which it once had.
var removedNames = map[string]string{
	"col.rev":     "use 'rev'",
	"col.zip":     "use 'zip'",
	"col.flatmap": "use 'flat-map'",

	// Never existed, but easy to expect.
	"col.reverse":  "use 'rev'",
	"col.flat-map": "use 'flat-map'",

	"TVar":       removedTransactions,
	"tvar-new":   removedTransactions,
	"tvar-read":  removedTransactions,
	"tvar-write": removedTransactions,
	"tvar-take":  removedTransactions,
	"tvar-put":   removedTransactions,
	"atomically": removedTransactions,
	"or-else":    removedTransactions + "; to do something else after an error, use 'handle'",
	"retry":      removedTransactions + "; to try again after an error, use 'handle' in a function that calls itself",
}

// RemovedNameHint is the message for a name in removedNames, or "" for any
// other name.
func RemovedNameHint(name string) string {
	hint, ok := removedNames[name]
	if !ok {
		return ""
	}
	return fmt.Sprintf("'%s' does not exist; %s", name, hint)
}

func unboundMessage(name string) string {
	if hint := RemovedNameHint(name); hint != "" {
		return hint
	}
	return fmt.Sprintf("unbound variable '%s'", name)
}
