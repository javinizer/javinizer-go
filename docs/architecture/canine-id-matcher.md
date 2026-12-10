# CANINE-C JAV ID Matcher Architecture

Javinizer provides an opt-in, pure-Go neural filename matcher (`file_matching.strategy: canine`) alongside the default heuristic regular-expression matcher (`file_matching.strategy: regex`). The neural path runs a pruned per-channel INT8 CANINE-C character-span model directly inside the Go binary from a single `.safetensors` artifact, keeping builds self-contained and free of Python, cgo, or external runtime dependencies.

## Matcher Routing and ID Normalization

ID extraction runs through `internal/matcher` (`MatchFile` / `MatchString` in `internal/matcher/matcher.go`):

1. **Custom override (`regex_enabled`)**: When `file_matching.regex_enabled` is enabled, user-supplied `regex_pattern` rules take highest precedence.
2. **Configured engine (`file_matching.strategy`)**: When custom regex matching is inactive or leaves the pattern unmatched, `MatchFile` routes to either the default `regex` pipeline or `matchFileCanine` when `file_matching.strategy` is set to `"canine"`.
3. **Multipart and separator alignment**: The `canine` backend operates on the normalized filename stem (`filepath.Base`), emits a canonical uppercase code (or an empty string when abstaining on non-JAV files), folds studio prefix separators into native scraper forms (`formatCanineIDForScraper`: `FC-2-*` to `FC2-*`, `1-PONDO-*` to `1PONDO-*`, `10-MUSUME-*` to `10MUSUME-*`, `1000-GIRI-*` to `1000GIRI-*`, `T-28-*`/`T-38-*` to `T28-*`/`T38-*`, and `NNN-AAA-*` series such as `259-LUXU-*` to `259LUXU-*`), and hands off to shared multipart suffix extraction (`-pt1`, `-cd2`, `-disc1`, `-disk1`, etc.).

## Model Architecture and Span Decoding

Implemented in [`internal/matcher/canine`](../../internal/matcher/canine), inference mirrors the CANINE-C architecture down to exact float tolerances:

1. **Character tokenization (`Predict`)**: Input filenames are converted to Unicode codepoints with `[CLS]` (`57344`) and `[SEP]` (`57345`) markers, padded up to a multiple of `DownsamplingRate` (`4`), and capped at `MaxLen`.
2. **Hash embeddings (`embedTokens`)**: Each codepoint is mapped across `NumHashFunctions` (`8`) prime hash buckets, dequantized from INT8 hash tables, summed with positional and token-type embeddings, and normalized with LayerNorm.
3. **Downsampled encoder stack (`runBertLayer`, `charsToMolecules`, `convProjection`)**:
   - An initial character-level local attention block encodes fine character context.
   - `charsToMolecules` applies a stride-4 quantized linear projection (`Conv1d(k=4, s=4)`) + GELU + LayerNorm while preserving index `0` (`[CLS]`), compressing sequence length by 4×.
   - `NumLayers` global Transformer layers process the compact molecule sequence.
   - `convProjection` concatenates character and upsampled molecule states across a padded `k=4` window, followed by GELU, LayerNorm, and a final character-level attention layer.
4. **Joint structured span decoding (`decodeHeads`, `Assemble`)**:
   - Concatenates the final character hidden state with fine character-ID and character-type embeddings (`featDim = hidden_size + char_dim + type_dim`).
   - Evaluates a unary start/end MLP (`span0` -> GELU -> `span2`) and a scaled biaffine scorer (`startProj`, `endProj`, `biaffW`) over all valid spans `(s, e)` with `1 <= s <= e < charLen` and `e - s < 28`, alongside the abstain candidate `(0, 0)` biased by `AbstainBias`.
   - Decodes two `[CLS]`-pooled linear heads to handle studio prefixes omitted from unlabelled stems (`Prefixes`) and zero-padding adjustments (`StripValues`), then constructs the final canonical ID via `Assemble`.

## Weight Artifact Format and Runtime Lifecycle

Model weights live in a standalone `.safetensors` file configured through `file_matching.canine_model_path`:

- **Container & metadata (`Load` in `internal/matcher/canine/model.go`)**: Reads the 8-byte header size, parses JSON tensor descriptors and `__metadata__.config_json` (`Meta`), and maps F32 vectors/embeddings alongside row-major symmetric INT8 linear weights paired with `<name>.scale` float32 vectors.
- **Shared cache (`LoadCached`)**: Maintains a process-wide `sync.RWMutex`-guarded cache keyed by `(filepath.Clean(path), size, modNano)`. Repeated scrapes reuse immutable `*Model` weights in memory, while replacing the model file on disk invalidates the stale entry automatically via size/mtime change.
- **Buffer pooling (`bertScratch`, `scratchPool`)**: Per-inference activations, attention buffers, and token workspaces are rented from a `sync.Pool` (`acquireScratch` / `releaseScratch`) and reused across calls, keeping per-prediction heap allocations around `~284 KB/op`.

## CPU Acceleration

Profile analysis shows dense `matMulQ8` operations (dequantize `int8` weight + multiply-accumulate against `float32` activations) account for the bulk of runtime compute. `matMulQ8` combines three layers of optimization:

1. **Bounded worker tiling (`matMulQ8`, `matMulQ8Rows`)**: Matrix work (`seq * outDim * in >= 1_000_000`) is partitioned by output rows across up to `min(GOMAXPROCS, 4)` goroutines, processing 4 sequence tokens simultaneously (`dotQ8x4`) so each `int8` weight row is loaded from memory once across 4 activation vectors.
2. **Architecture-specific SIMD kernels**:
   - **`amd64` (`kernels_amd64.go`, `kernels_amd64.s`)**: Runtime feature detection via `golang.org/x/sys/cpu` (`cpu.X86.HasAVX2 && cpu.X86.HasFMA`) selects `dotQ8x4AVX2` and `dotQ8x1AVX2`, widening 8 signed bytes at a time via `VPMOVSXBD` + `VCVTDQ2PS` and accumulating with `VFMADD231PS` across 16-element unrolled loops with 8-element and scalar tails.
   - **`arm64` (`kernels_arm64.go`, `kernels_arm64.s`)**: Uses ARMv8-A NEON/ASIMD (`dotQ8x4NEON` / `dotQ8x1NEON`), widening 16 signed bytes (`VLD1.P`, `VSXTL`/`VSXTL2`, `VSCVTF`) and driving `VFMLA` across 4×4-lane float32 accumulators with horizontal `VFADDP` reduction and scalar tail handling.
   - **Portable fallback (`kernels_generic.go`, `ops.go`)**: Pure-Go `dotQ8x1Scalar` and `dotQ8x4Scalar` execute when building with `-tags purego`, targeting other architectures, or running on x86-64 CPUs using baseline ISA extensions.

On `Intel(R) Xeon(R) CPU E3-1270 v6 @ 3.80GHz`, AVX2+FMA acceleration lowers single-file `BenchmarkPredict` latency from `~322.7 ms/op` (scalar) to `~69.2 ms/op` (`~4.7x` speedup) with 50/50 exact parity against golden reference outputs.

## Configuration and Verification

Enable the matcher in `config.yaml`:

```yaml
file_matching:
  strategy: canine
  canine_model_path: /path/to/canine_int8.safetensors
```

See [Configuration Reference](../02-configuration.md#file-matching) for schema validation rules (`ValidateConfig` requires an explicit `canine_model_path` when `strategy` is `canine`).

To verify numerical parity across SIMD and scalar backends and benchmark local throughput:

```bash
# Native SIMD backend + golden vector parity
CANINE_MODEL_PATH=/path/to/canine_int8.safetensors \
CANINE_GOLDEN_PATH=/path/to/golden_vectors.json \
go test -v ./internal/matcher/...

# Portable pure-Go scalar fallback verification
CANINE_MODEL_PATH=/path/to/canine_int8.safetensors \
CANINE_GOLDEN_PATH=/path/to/golden_vectors.json \
go test -tags purego -v ./internal/matcher/canine

# CPU latency benchmark
CANINE_MODEL_PATH=/path/to/canine_int8.safetensors \
go test -run='^$' -bench=BenchmarkPredict -benchmem ./internal/matcher/canine
```
