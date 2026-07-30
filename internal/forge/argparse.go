package forge

import "fmt"

// flagKind is the type of value a CLI flag accepts.
type flagKind int

const (
	flagString flagKind = iota
	flagBool
)

type flagSpec struct {
	kind  flagKind
	short string // optional short form without leading dash, e.g. "m"
}

// parsedFlags is the result of parseFlags: known --long/-short flags plus
// leftover positional arguments, in the spirit of node:util's parseArgs.
type parsedFlags struct {
	values      map[string]string
	bools       map[string]bool
	positionals []string
}

func (p parsedFlags) str(name string) (string, bool) {
	v, ok := p.values[name]
	return v, ok
}

func (p parsedFlags) boolVal(name string) bool { return p.bools[name] }

func findSpecByShort(specs map[string]flagSpec, short string) (string, flagSpec, bool) {
	for name, spec := range specs {
		if spec.short == short {
			return name, spec, true
		}
	}
	return "", flagSpec{}, false
}

// parseFlags scans args for --name/-short flags declared in specs. Unknown
// flags, or a missing value for a string flag, are errors — mirroring
// node:util parseArgs' strict mode. Positional arguments are collected only
// if allowPositionals is true; otherwise any bare token is an error.
func parseFlags(args []string, specs map[string]flagSpec, allowPositionals bool) (parsedFlags, error) {
	result := parsedFlags{values: map[string]string{}, bools: map[string]bool{}}
	i := 0
	for i < len(args) {
		tok := args[i]
		var name string
		var spec flagSpec
		var ok bool
		switch {
		case len(tok) > 2 && tok[:2] == "--":
			name = tok[2:]
			spec, ok = specs[name]
			if !ok {
				return result, fmt.Errorf("不明なオプションです: --%s", name)
			}
		case len(tok) > 1 && tok[0] == '-' && tok != "-":
			name, spec, ok = findSpecByShort(specs, tok[1:])
			if !ok {
				return result, fmt.Errorf("不明なオプションです: %s", tok)
			}
		default:
			if !allowPositionals {
				return result, fmt.Errorf("想定しない引数です: %s", tok)
			}
			result.positionals = append(result.positionals, tok)
			i++
			continue
		}
		if spec.kind == flagBool {
			result.bools[name] = true
			i++
			continue
		}
		if i+1 >= len(args) {
			return result, fmt.Errorf("%s には値が必要です", tok)
		}
		result.values[name] = args[i+1]
		i += 2
	}
	return result, nil
}
