package vlmserver

import "strings"

var supportedCPUFlags = []string{"avx", "avx2", "fma", "f16c", "bmi2"}

func parseCPUFlags(cpuinfo string) []string {
	present := make(map[string]bool, len(supportedCPUFlags))
	for _, line := range strings.Split(cpuinfo, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "flags" {
			continue
		}
		for _, flag := range strings.Fields(val) {
			for _, want := range supportedCPUFlags {
				if flag == want {
					present[want] = true
				}
			}
		}
	}
	var out []string
	for _, flag := range supportedCPUFlags {
		if present[flag] {
			out = append(out, flag)
		}
	}
	return out
}

func hasCPUFlag(flags []string, flag string) bool {
	for _, f := range flags {
		if f == flag {
			return true
		}
	}
	return false
}
