package run

import "regexp"

var mountSizeRx = regexp.MustCompile(`^[0-9]+[kKmMgG]?$`)

func validMountSize(s string) bool {
	return mountSizeRx.MatchString(s)
}
