package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/pflag"
)

type config struct {
	Label         string
	TraceFile     string
	NoTrace       bool
	RedactSecrets bool
	RedactKeys    redactKeysFlag
	RedactValues  redactValuesFlag
	RedactPaths   redactPathsFlag
}

func loadConfig() (config, bool, error) {
	const configFile = ".mcpsnoop.toml"

	f, err := os.Open(configFile)
	if os.IsNotExist(err) {
		return config{}, false, nil
	}
	if err != nil {
		return config{}, false, err
	}
	defer f.Close()

	cfg, err := parseConfig(f)
	if err != nil {
		return config{}, false, err
	}

	return cfg, true, nil
}

func parseValue(raw string) (string, error) {
	value := strings.TrimSpace(raw)

	if strings.HasPrefix(value, "[") {
		return "", fmt.Errorf("array values are not supported")
	}

	if strings.HasPrefix(value, `"`) {
		rest := value[1:]
		quote := strings.Index(rest, `"`)

		if quote == -1 {
			return "", fmt.Errorf("unterminated quoted value")
		}

		end := quote + 1

		if strings.TrimSpace(value[end+1:]) != "" {
			return "", fmt.Errorf("unexpected content after quoted value")
		}

		return value[1:end], nil
	}

	if i := strings.Index(value, "#"); i >= 0 {
		return "", fmt.Errorf("unexpected content after value")
	}

	return value, nil
}

func parseConfig(r io.Reader) (config, error) {
	var cfg config

	scanner := bufio.NewScanner(r)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			return config{}, fmt.Errorf("invalid config line: %q", line)
		}

		key := strings.TrimSpace(parts[0])

		value, err := parseValue(parts[1])
		if err != nil {
			return config{}, fmt.Errorf("invalid value for %q: %w", key, err)
		}

		switch key {
		case "label":
			cfg.Label = value

		case "trace-file":
			cfg.TraceFile = value

		case "no-trace":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return config{}, fmt.Errorf("invalid value for %q: %w", key, err)
			}
			cfg.NoTrace = b

		case "redact-secrets":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return config{}, fmt.Errorf("invalid value for %q: %w", key, err)
			}
			cfg.RedactSecrets = b

		case "redact-key":
			// Set appends, so repeated redact-key lines accumulate instead of the
			// last one silently winning and dropping a redaction rule.
			if err := cfg.RedactKeys.Set(value); err != nil {
				return config{}, err
			}

		case "redact-value":
			// Set validates the regex exactly as the command-line flag does.
			if err := cfg.RedactValues.Set(value); err != nil {
				return config{}, err
			}

		case "redact-path":
			if err := cfg.RedactPaths.Set(value); err != nil {
				return config{}, err
			}

		default:
			return config{}, fmt.Errorf("unknown config key %q", key)
		}
	}

	if err := scanner.Err(); err != nil {
		return config{}, err
	}

	return cfg, nil
}

// applyConfig fills in, from cfg, every setting the command line left at its
// default. A flag given explicitly wins, and warn hears about the one case where
// that takes something away with it.
func applyConfig(
	fs *pflag.FlagSet,
	cfg config,
	ok bool,
	label, traceFile *string,
	noTrace, redactSecrets *bool,
	redactKeys *redactKeysFlag,
	redactValues *redactValuesFlag,
	redactPaths *redactPathsFlag,
	warn io.Writer,
) {
	if !ok {
		return
	}

	if !fs.Changed("label") {
		*label = cfg.Label
	}

	if traceFile != nil && !fs.Changed("trace-file") {
		*traceFile = cfg.TraceFile
	}

	if !fs.Changed("no-trace") {
		*noTrace = cfg.NoTrace
	}

	if !fs.Changed("redact-secrets") {
		*redactSecrets = cfg.RedactSecrets
	}

	if !fs.Changed("redact-key") {
		*redactKeys = cfg.RedactKeys
	}

	if !fs.Changed("redact-value") {
		*redactValues = cfg.RedactValues
	}

	if !fs.Changed("redact-path") {
		*redactPaths = cfg.RedactPaths
	}

	// A redaction flag given explicitly replaces the list the file names, as
	// every flag replaces what the file says, and until now that was silent.
	// Naming one more key on the command line dropped the ones the file names,
	// and the capture was scrubbed by neither. One line on the runs that do it
	// says which flag, and how many rules it is leaving out, and no more than
	// that. A rule can itself be something not to print: a key, a path or a
	// pattern that spells out what it is there to scrub.
	replaced := func(flag string, superseded int) {
		if superseded == 0 {
			return
		}
		fmt.Fprintf(warn, "mcpsnoop: --%s replaces the %d rule(s) that %s in .mcpsnoop.toml names, so this run does not scrub by them\n",
			flag, superseded, flag)
	}
	if fs.Changed("redact-key") {
		replaced("redact-key", len(cfg.RedactKeys))
	}
	if fs.Changed("redact-value") {
		replaced("redact-value", len(cfg.RedactValues))
	}
	if fs.Changed("redact-path") {
		replaced("redact-path", len(cfg.RedactPaths))
	}
}
