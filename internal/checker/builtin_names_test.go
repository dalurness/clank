package checker

import (
	"regexp"
	"testing"
)

func TestBuiltinTypeNamesAreComplete(t *testing.T) {
	names := regexp.MustCompile(`[A-Z]\w+`)
	for fn, typ := range BuiltinTypes() {
		for _, name := range names.FindAllString(showType(typ), -1) {
			if !BuiltinTypeNames[name] {
				t.Errorf("%s uses %s, which BuiltinTypeNames lacks", fn, name)
			}
		}
	}
}
