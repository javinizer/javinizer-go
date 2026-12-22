package workflow

import (
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
)

// ResolvePreset validates and normalizes a preset string.
func ResolvePreset(preset string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(preset))
	switch normalized {
	case "", "conservative", "gap-fill", "aggressive":
		return normalized, nil
	default:
		return "", fmt.Errorf("%w %q (expected one of: conservative, gap-fill, aggressive)", ErrInvalidPreset, preset)
	}
}

// ResolveOperationMode parses an operation mode string into an OperationMode.
func ResolveOperationMode(mode string) (operationmode.OperationMode, error) {
	if mode == "" {
		return operationmode.OperationModeOrganize, nil
	}
	parsed, err := operationmode.ParseOperationMode(mode)
	if err != nil {
		return operationmode.OperationModeOrganize, fmt.Errorf("invalid operation mode %q: %w", mode, err)
	}
	return parsed, nil
}

// ResolveLinkMode parses a link mode string and returns the validated organizer.LinkMode.
func ResolveLinkMode(mode string) (organizer.LinkMode, error) {
	return organizer.ParseLinkMode(mode)
}

// ResolvedSeamStrings holds the typed, validated results of resolving all string-typed seam parameters.
type ResolvedSeamStrings struct {
	OperationMode  operationmode.OperationMode
	LinkMode       organizer.LinkMode
	ScalarStrategy nfo.MergeStrategy
	ArrayStrategy  bool
}

// SeamStringsInput collects the raw string-typed seam parameters from a caller (API request, CLI flags, TUI options).
type SeamStringsInput struct {
	OperationMode  string
	LinkMode       string
	Preset         string
	ScalarStrategy string
	ArrayStrategy  string
}

// ResolveSeamStrings resolves all non-empty seam string inputs to their typed equivalents and returns the result.
func ResolveSeamStrings(in SeamStringsInput) (*ResolvedSeamStrings, error) {
	var errs []string
	addErr := func(err error, format string, args ...any) {
		if err != nil {
			if format != "" {
				errs = append(errs, fmt.Errorf(format, append(args, err)...).Error())
			} else {
				errs = append(errs, err.Error())
			}
		}
	}

	resolvedOpMode, err := ResolveOperationMode(in.OperationMode)
	addErr(err, "")

	resolvedLinkMode, err := ResolveLinkMode(in.LinkMode)
	addErr(err, "")

	resolvedScalar, err := nfo.ParseScalarStrategy(in.ScalarStrategy)
	addErr(err, "invalid scalar strategy %q: %w", in.ScalarStrategy)
	if in.ScalarStrategy == "" {
		resolvedScalar = nfo.PreferNFO
	}

	resolvedArray, err := nfo.ParseArrayStrategy(in.ArrayStrategy)
	addErr(err, "invalid array strategy %q: %w", in.ArrayStrategy)
	if in.ArrayStrategy == "" {
		resolvedArray = true
	}

	if in.Preset != "" {
		_, err := ResolvePreset(in.Preset)
		addErr(err, "")
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	if in.Preset != "" {
		if resolvedScalar, resolvedArray, err = nfo.ApplyPresetTyped(in.Preset, resolvedScalar, resolvedArray); err != nil {
			return nil, err
		}
	}

	return &ResolvedSeamStrings{
		OperationMode:  resolvedOpMode,
		LinkMode:       resolvedLinkMode,
		ScalarStrategy: resolvedScalar,
		ArrayStrategy:  resolvedArray,
	}, nil
}
