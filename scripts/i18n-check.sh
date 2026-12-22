#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
FE_DIR="$REPO_ROOT/web/frontend"
FE_MSG_DIR="$FE_DIR/messages"
FE_SETTINGS="$FE_DIR/project.inlang/settings.json"
FE_PARAGLIDE_DIR="$FE_DIR/src/lib/paraglide"
TUI_DIR="$REPO_ROOT/internal/tui/localization/locales"
errors=0
warnings=0

err() { echo "ERROR: $*" >&2; errors=$((errors + 1)); }
warn() { echo "WARN:  $*" >&2; warnings=$((warnings + 1)); }
info() { echo "       $*"; }

require_jq() {
	if ! command -v jq >/dev/null 2>&1; then
		echo "ERROR: jq is required but not installed (install jq to run i18n-check)" >&2
		exit 2
	fi
}

is_canonical_bcp47() {
	local tag="$1"
	[[ "$tag" =~ ^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})*$ ]] && [[ "$tag" != *_* ]]
}

fe_keys() { jq -r 'del(."$schema") | keys[]' "$1" | LC_ALL=C sort; }
fe_keys_unsorted() { jq -r 'del(."$schema") | keys[]' "$1"; }
fe_placeholder_map() {
	jq -r 'del(."$schema") | to_entries[] | .key as $k | [(.value | .. | strings)] | join("\u0000") | [scan("[{][a-zA-Z_][a-zA-Z0-9_]*[}]")] | unique | "\($k)\t\(join(","))"' "$1" | LC_ALL=C sort
}
fe_selector_map() {
	jq -r 'del(."$schema") | to_entries[] | select(.value | type == "array") | .key as $k | (.value | [.[].selectors // [] | .[]] | unique) | "\($k)\t\(join(","))"' "$1" | LC_ALL=C sort
}
tui_keys() { jq -r 'keys[]' "$1" | LC_ALL=C sort; }
tui_placeholder_map() {
	jq -r 'to_entries[] | .key as $k | [(.value | .. | strings)] | join("\u0000") | [scan("[{][{][.][A-Za-z_][A-Za-z0-9_]*[}]")] | unique | "\($k)\t\(join(","))"' "$1" | LC_ALL=C sort
}

validate_frontend() {
	echo "== Frontend catalog (Paraglide) =="
	if [ ! -f "$FE_SETTINGS" ]; then
		err "missing Inlang settings: $FE_SETTINGS"
		return
	fi
	local fe_locales base_locale
	fe_locales="$(jq -r '.locales[]' "$FE_SETTINGS")"
	base_locale="$(jq -r '.baseLocale' "$FE_SETTINGS")"
	if [ -z "$fe_locales" ]; then
		err "no locales declared in $FE_SETTINGS"
		return
	fi
	local locale
	for locale in $fe_locales; do
		local file="$FE_MSG_DIR/$locale.json"
		if [ ! -f "$file" ]; then
			err "frontend: locale '$locale' declared in settings but missing $file"
			continue
		fi
		is_canonical_bcp47 "$locale" || err "frontend: locale filename '$locale' is not canonical BCP 47 (use hyphens, e.g. ja-JP not ja_JP)"
		if ! jq empty "$file" 2>/dev/null; then
			err "frontend: $file is not valid JSON (or has duplicate keys)"
			continue
		fi
		diff -q <(fe_keys_unsorted "$file") <(fe_keys "$file") >/dev/null || \
			warn "frontend: $locale.json keys are not sorted asc (run the Inlang formatter / Paraglide compile to re-sort)"
		local bad_plural
		bad_plural="$(jq -r 'del(."$schema") | to_entries[] | select((.value | type) == "object") | .key' "$file")"
		[ -n "$bad_plural" ] && err "frontend: $locale.json has object-form messages (expected string or plural array): $bad_plural"
	done
	local en_file="$FE_MSG_DIR/$base_locale.json"
	if [ ! -f "$en_file" ]; then
		err "frontend: base locale catalog missing: $en_file"
		return
	fi
	local en_keys_file en_count en_ph_file en_sel_file
	en_keys_file="$(mktemp)"; en_ph_file="$(mktemp)"; en_sel_file="$(mktemp)"
	fe_keys "$en_file" >"$en_keys_file"
	en_count="$(wc -l <"$en_keys_file" | tr -d ' ')"
	info "frontend base '$base_locale': $en_count message keys"
	fe_placeholder_map "$en_file" >"$en_ph_file"
	fe_selector_map "$en_file" >"$en_sel_file"
	for locale in $fe_locales; do
		[ "$locale" = "$base_locale" ] && continue
		local t_file="$FE_MSG_DIR/$locale.json"
		[ -f "$t_file" ] || continue
		local t_keys_file t_count missing stale remnants t_ph_file ph_mismatch t_sel_file sel_mismatch
		t_keys_file="$(mktemp)"
		fe_keys "$t_file" >"$t_keys_file"
		t_count="$(wc -l <"$t_keys_file" | tr -d ' ')"
		missing="$(comm -23 "$t_keys_file" "$en_keys_file")"
		[ -n "$missing" ] && err "frontend: $locale.json has $(printf '%s\n' "$missing" | grep -c . || true) key(s) missing from English base (e.g. $(printf '%s\n' "$missing" | head -1))"
		stale="$(comm -13 "$t_keys_file" "$en_keys_file")"
		[ -n "$stale" ] && warn "frontend: $locale.json is missing $(printf '%s\n' "$stale" | grep -c . || true) key(s) present in English (incomplete translation)"
		remnants="$(jq -r 'del(."$schema") | keys[]' "$t_file" | grep -E '_(one|other)$' || true)"
		if [ -n "$remnants" ]; then
			local r base
			for r in $remnants; do
				base="${r%_one}"; base="${base%_other}"
				grep -qx "$base" "$en_keys_file" || warn "frontend: $locale.json has split-key remnant '$r' with no base key '$base'"
			done
		fi
		t_ph_file="$(mktemp)"; fe_placeholder_map "$t_file" >"$t_ph_file"
		ph_mismatch="$(join -t$'\t' "$en_ph_file" "$t_ph_file" | awk -F'\t' '$2 != $3 {print $1}')"
		[ -n "$ph_mismatch" ] && err "frontend: $locale.json placeholder mismatch vs English for: $(printf '%s, ' $ph_mismatch)"
		rm -f "$t_ph_file"
		t_sel_file="$(mktemp)"; fe_selector_map "$t_file" >"$t_sel_file"
		sel_mismatch="$(join -t$'\t' "$en_sel_file" "$t_sel_file" | awk -F'\t' '$2 != $3 {print $1}')"
		[ -n "$sel_mismatch" ] && err "frontend: $locale.json plural selector mismatch vs English for: $(printf '%s, ' $sel_mismatch)"
		rm -f "$t_sel_file"
		if [ "$en_count" -gt 0 ]; then
			local status="incomplete"
			[ "$t_count" -eq "$en_count" ] && status="complete"
			info "frontend coverage [$locale]: $t_count/$en_count = $((t_count * 100 / en_count))% ($status)"
		fi
		rm -f "$t_keys_file"
	done
	rm -f "$en_keys_file" "$en_ph_file" "$en_sel_file"
	validate_paraglide_freshness
}

validate_paraglide_freshness() {
	echo "== Paraglide generated output =="
	if [ ! -d "$FE_DIR/node_modules/@inlang/paraglide-js" ]; then
		warn "skipping Paraglide freshness check: @inlang/paraglide-js not installed (run 'npm ci --prefix web/frontend')"
		return
	fi
	local existed=0 before_hash="" after_hash=""
	[ -d "$FE_PARAGLIDE_DIR" ] && existed=1
	[ "$existed" -eq 1 ] && before_hash="$(find "$FE_PARAGLIDE_DIR" -type f -print0 2>/dev/null | LC_ALL=C sort -z | xargs -0 shasum 2>/dev/null | shasum | awk '{print $1}')"
	if ! (cd "$FE_DIR" && npx --no-install @inlang/paraglide-js compile --project ./project.inlang --outdir ./src/lib/paraglide >/dev/null 2>&1); then
		err "Paraglide compile failed (complex plural/select messages may not compile) — run 'cd web/frontend && npx @inlang/paraglide-js compile' to see errors"
		return
	fi
	if [ "$existed" -eq 1 ]; then
		after_hash="$(find "$FE_PARAGLIDE_DIR" -type f -print0 2>/dev/null | LC_ALL=C sort -z | xargs -0 shasum 2>/dev/null | shasum | awk '{print $1}')"
		if [ "$before_hash" != "$after_hash" ]; then
			warn "Paraglide generated output was stale and has been regenerated (output is gitignored; 'make web-build' / vite dev also regenerate it). If compile keeps reporting changes, run 'cd web/frontend && npx @inlang/paraglide-js compile'."
		else
			info "Paraglide generated output is up to date"
		fi
	else
		info "Paraglide generated output created (fresh checkout; nothing to diff)"
	fi
}

validate_tui() {
	echo "== TUI catalog (go-i18n) =="
	local en_file="$TUI_DIR/active.en.json"
	if [ ! -f "$en_file" ]; then
		err "missing TUI base catalog: $en_file"
		return
	fi
	if ! jq empty "$en_file" 2>/dev/null; then
		err "TUI: active.en.json is not valid JSON (or has duplicate keys)"
		return
	fi
	local file locale
	for file in "$TUI_DIR"/active.*.json; do
		[ -f "$file" ] || continue
		locale="$(basename "$file" | sed -E 's/^active\.(.*)\.json$/\1/')"
		is_canonical_bcp47 "$locale" || err "TUI: locale filename '$locale' is not canonical BCP 47 (use hyphens, e.g. ja-JP not ja_JP)"
		if ! jq empty "$file" 2>/dev/null; then
			err "TUI: $file is not valid JSON (or has duplicate keys)"
			continue
		fi
		local missing_desc missing_other one_no_other
		missing_desc="$(jq -r 'to_entries[] | select((.value|has("description"))|not) | .key' "$file")"
		missing_other="$(jq -r 'to_entries[] | select((.value|has("other"))|not) | .key' "$file")"
		one_no_other="$(jq -r 'to_entries[] | select(.value|has("one")) | select((.value|has("other"))|not) | .key' "$file")"
		[ -n "$missing_desc" ] && err "TUI: $locale missing 'description' for: $(printf '%s, ' $missing_desc)"
		[ -n "$missing_other" ] && err "TUI: $locale missing 'other' form for: $(printf '%s, ' $missing_other)"
		[ -n "$one_no_other" ] && err "TUI: $locale has 'one' without 'other' for: $(printf '%s, ' $one_no_other)"
	done
	local en_keys_file en_count en_ph_file
	en_keys_file="$(mktemp)"; en_ph_file="$(mktemp)"
	tui_keys "$en_file" >"$en_keys_file"
	en_count="$(wc -l <"$en_keys_file" | tr -d ' ')"
	info "TUI base 'en': $en_count message keys"
	tui_placeholder_map "$en_file" >"$en_ph_file"
	for file in "$TUI_DIR"/active.*.json; do
		[ -f "$file" ] || continue
		locale="$(basename "$file" | sed -E 's/^active\.(.*)\.json$/\1/')"
		[ "$locale" = "en" ] && continue
		local t_keys_file t_count missing t_ph_file ph_mismatch
		t_keys_file="$(mktemp)"; t_ph_file="$(mktemp)"
		tui_keys "$file" >"$t_keys_file"
		t_count="$(wc -l <"$t_keys_file" | tr -d ' ')"
		missing="$(comm -23 "$t_keys_file" "$en_keys_file")"
		[ -n "$missing" ] && err "TUI: $locale has $(printf '%s\n' "$missing" | grep -c . || true) key(s) missing from English base (e.g. $(printf '%s\n' "$missing" | head -1))"
		tui_placeholder_map "$file" >"$t_ph_file"
		ph_mismatch="$(join -t$'\t' "$en_ph_file" "$t_ph_file" | awk -F'\t' '$2 != $3 {print $1}')"
		[ -n "$ph_mismatch" ] && err "TUI: $locale placeholder mismatch vs English for: $(printf '%s, ' $ph_mismatch)"
		if [ "$en_count" -gt 0 ]; then
			local status="incomplete"
			[ "$t_count" -eq "$en_count" ] && status="complete"
			info "TUI coverage [$locale]: $t_count/$en_count = $((t_count * 100 / en_count))% ($status)"
		fi
		rm -f "$t_keys_file" "$t_ph_file"
	done
	rm -f "$en_keys_file" "$en_ph_file"
}

main() {
	require_jq
	echo "i18n-check: validating catalogs in $REPO_ROOT"
	validate_frontend
	echo
	validate_tui
	echo
	echo "== Summary =="
	echo "       errors:   $errors"
	echo "       warnings: $warnings"
	if [ "$errors" -gt 0 ]; then
		echo "i18n-check: FAILED (errors found)" >&2
		exit 1
	fi
	echo "i18n-check: OK (warnings allowed)"
	exit 0
}

main "$@"
