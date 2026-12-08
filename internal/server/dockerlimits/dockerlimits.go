// Package dockerlimits reads the CPU and memory limits a docker run argument
// list states, the way docker reads them. Before container limits were typed
// launch fields (ADR 0121) they could only be written as docker args; the
// upgrade moves them out (store) and a launch recorded before then still
// carries them there (the template export's check).
package dockerlimits

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Limits are the limits an argument list states; zero is none.
type Limits struct {
	CPUMillis   int64
	MemoryBytes int64
}

// Dropped is a limit option that has no typed field or does not parse.
type Dropped struct {
	Option, Value string
	// Reason says why, in English, for a log line.
	Reason string
}

// options are the docker run options that state a CPU or memory limit, in
// their long spelling; -m is --memory.
var options = map[string]bool{
	"--cpus": true, "--cpu-quota": true, "--cpu-period": true,
	"--memory": true, "--memory-swap": true, "--memory-reservation": true,
}

// shortValueLetters are the docker run short options that take a value; the
// rest of a combined short token after one of them is its value.
const shortValueLetters = "acehlmpuvw"

// Split returns args without the limit options and their values, the limits
// they state, and what was dropped. Each option is read as docker reads it,
// the last one stated winning:
//
//   - --cpus becomes millicores; --cpu-quota over --cpu-period (docker's
//     default period 100000) too, unless --cpus is also stated, which wins
//     (docker refuses both together);
//   - -m/--memory becomes bytes (RAMBytes);
//   - --memory-swap, --memory-reservation, a lone --cpu-period and a value
//     that does not parse are dropped.
//
// kept is args itself when nothing was taken out.
func Split(args []string) (kept []string, limits Limits, dropped []Dropped) {
	stated := map[string]string{}
	var order []string
	for i := 0; i < len(args); i++ {
		option, value, hasValue, rest := limitOption(strings.TrimSpace(args[i]))
		if option == "" {
			kept = append(kept, args[i])
			continue
		}
		if rest != "" {
			kept = append(kept, rest)
		}
		if !hasValue && i+1 < len(args) {
			i++
			value = strings.TrimSpace(args[i])
		}
		if _, seen := stated[option]; !seen {
			order = append(order, option)
		}
		stated[option] = value
	}
	if len(order) == 0 {
		return args, Limits{}, nil
	}
	if kept == nil {
		kept = []string{}
	}
	// docker reads 0 (and a quota of -1) as no limit, which is what an
	// unset field already means, so nothing is lost by dropping it.
	const noLimit = "states no limit, the same as leaving the field unset"
	drop := func(option, reason string) {
		dropped = append(dropped, Dropped{Option: option, Value: stated[option], Reason: reason})
	}
	if value, ok := stated["--cpus"]; ok {
		if cpus, err := strconv.ParseFloat(value, 64); err == nil && cpus > 0 && cpus*1000 < math.MaxInt64 {
			limits.CPUMillis = int64(math.Round(cpus * 1000))
		} else if err == nil && cpus == 0 {
			drop("--cpus", noLimit)
		} else {
			drop("--cpus", "not a CPU count")
		}
		for _, option := range []string{"--cpu-quota", "--cpu-period"} {
			if _, ok := stated[option]; ok {
				drop(option, "--cpus is also stated, which docker refuses together; --cpus is kept")
			}
		}
	} else if value, ok := stated["--cpu-quota"]; ok {
		period := int64(100000)
		if p, ok := stated["--cpu-period"]; ok {
			if parsed, err := strconv.ParseInt(p, 10, 64); err == nil && parsed > 0 {
				period = parsed
			} else {
				period = 0
			}
		}
		if quota, err := strconv.ParseInt(value, 10, 64); err == nil && quota > 0 && period > 0 && quota <= math.MaxInt64/1000 {
			limits.CPUMillis = quota * 1000 / period
		} else if err == nil && quota <= 0 {
			drop("--cpu-quota", noLimit)
		} else {
			drop("--cpu-quota", "not a CPU quota over a period")
		}
	} else if _, ok := stated["--cpu-period"]; ok {
		drop("--cpu-period", "a period without a quota limits nothing")
	}
	if value, ok := stated["--memory"]; ok {
		if bytes, ok := RAMBytes(value); ok && bytes > 0 {
			limits.MemoryBytes = bytes
		} else if ok && bytes == 0 {
			drop("--memory", noLimit)
		} else {
			drop("--memory", "not a memory size")
		}
	}
	if _, ok := stated["--memory-swap"]; ok {
		drop("--memory-swap", "containers get no swap beyond their memory limit")
	}
	if _, ok := stated["--memory-reservation"]; ok {
		drop("--memory-reservation", "a soft reservation has no field and is not a limit")
	}
	return kept, limits, dropped
}

// limitOption reads one token. option is the limit option it states ("" when
// none), value its inline value when hasValue, and rest what a combined short
// token keeps before -m (the -it of -itm).
func limitOption(token string) (option, value string, hasValue bool, rest string) {
	if strings.HasPrefix(token, "--") {
		name, inline, found := strings.Cut(token, "=")
		if !found {
			name, inline, found = strings.Cut(token, " ")
		}
		if !options[name] {
			return "", "", false, ""
		}
		return name, strings.TrimSpace(inline), found, ""
	}
	if !strings.HasPrefix(token, "-") || len(token) < 2 {
		return "", "", false, ""
	}
	for i := 1; i < len(token); i++ {
		letter := token[i]
		if letter == 'm' {
			if i > 1 {
				rest = token[:i]
			}
			inline := strings.TrimSpace(token[i+1:])
			return "--memory", inline, inline != "", rest
		}
		if strings.IndexByte(shortValueLetters, letter) >= 0 {
			break
		}
	}
	return "", "", false, ""
}

// ramSize is the memory size docker run accepts (go-units RAMInBytes): a
// decimal number and an optional binary unit, k to p, case-insensitive,
// optionally followed by i and b.
var ramSize = regexp.MustCompile(`^(\d+(\.\d+)*) ?([kKmMgGtTpP])?[iI]?[bB]?$`)

// RAMBytes converts a memory size the way docker does.
func RAMBytes(value string) (int64, bool) {
	match := ramSize.FindStringSubmatch(value)
	if match == nil {
		return 0, false
	}
	size, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, false
	}
	shift := map[string]uint{"": 0, "k": 10, "m": 20, "g": 30, "t": 40, "p": 50}[strings.ToLower(match[3])]
	bytes := size * float64(uint64(1)<<shift)
	if bytes >= math.MaxInt64 {
		return 0, false
	}
	return int64(bytes), true
}
