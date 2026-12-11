# CANINE-C JAV ID Matcher Architecture

Javinizer provides an opt-in, pure-Go neural filename matcher (`file_matching.strategy: canine`) alongside the default heuristic regular-expression matcher (`file_matching.strategy: regex`). The neural path runs a pruned per-channel INT8 CANINE-C character-span model directly inside the Go binary from a single `.safetensors` artifact, keeping builds self-contained and free of Python, cgo, or external runtime dependencies.

## Matcher Routing and ID Normalization

ID extraction runs through `internal/matcher` (`MatchFile` / `MatchString` in `internal/matcher/matcher.go`):

1. **Custom override (`regex_enabled`)**: When `file_matching.regex_enabled` is enabled, user-supplied `regex_pattern` rules take highest precedence.
2. **Configured engine (`file_matching.strategy`)**: When custom regex matching is inactive or leaves the pattern unmatched, `MatchFile` routes to either the default `regex` pipeline or `matchFileCanine` when `file_matching.strategy` is set to `"canine"`.
3. **Basename-first input, formatting, and multipart detection (`matchFileCanine`, `matchStringCanine`, `resolveCanineIDAndRemainder`)**:
   - Both `MatchFile` and `MatchString` evaluate the filename basename (retaining its extension) first so directory names sit outside primary span selection; when the model abstains on the basename alone and a parent directory is available, `matchFileCanine` / `matchStringCanine` retries once with `parentDir/basename`.
   - `formatCanineIDForScraper` starts from the model's extracted `RawSpan` (retaining original casing boundaries, zero-padding, alphanumeric studio codes such as `S2M-012` / `MKBD-S120` / `3DSVR-0123`, single-letter codes such as `N1234`, and digit underscores such as `1PONDO-120419_001`), cleans surrounding noise separators, folds studio separators (`FC-2-*` -> `FC2-*`, `1-PONDO-*` -> `1PONDO-*`, `10-MUSUME-*` -> `10MUSUME-*`, `1000-GIRI-*` -> `1000GIRI-*`, `T-28-*`/`T-38-*` -> `T28-*`/`T38-*`, `259-LUXU-*` -> `259LUXU-*`), inserts a hyphen into glued `AAANNN` / `T28NNN` forms, and prepends `Prediction.Prefix` when absent from the span. `Canonical` remains available for standardized benchmark comparisons.
   - `resolveCanineIDAndRemainder` slices the trailing filename segment directly after `Prediction.SpanEnd` inside the extensionless stem, folds any immediately following remaster marker (`H`, `HD`, `AI`) via `splitRemasterMarker` while setting `RemasterMarker`, and passes the trimmed remainder to `DetectPartSuffix` for reliable multipart extraction (`-pt1`, `-cd2`, `-disc1`, `-disk1`, `-1`, etc.).

## Model Architecture and Span Decoding

Implemented in [`internal/matcher/canine`](../../internal/matcher/canine), inference mirrors the CANINE-C architecture down to exact float tolerances:

1. **Character tokenization (`Predict`)**: Input filenames are converted to Unicode codepoints with `[CLS]` (`57344`) and `[SEP]` (`57345`) markers, padded to at least `DownsamplingRate` (`4`), and capped at `MaxLen`.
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

- **Container & metadata (`Load` in `internal/matcher/canine/model.go`)**: Reads the 8-byte header size, parses JSON tensor descriptors and `__metadata__.config_json` (`Meta`), verifies architectural invariants (`validateMeta` and `bindWeights` check divisibility of `HiddenSize` by `NumHeads` and `NumHashFunctions`, positive strides/lengths/head dimensions, expected `head.span.0`/`head.span.2` `[2, spanHidden]`/`head.start_proj`/`head.end_proj` tensor dimensions, and matching `head.prefix.weight`/`head.strip.weight` row counts), and maps F32 vectors/embeddings alongside row-major symmetric INT8 linear weights paired with `<name>.scale` float32 vectors. At load time, `decodeSafetensorsQ8` also precomputes per-row `int32` weight sums (`RowSums`) for zero-point compensation in W8A8 integer matrix multiplication.
- **Bounded LRU cache & fail-fast reload (`LoadCached`, `hot_reload.go`, `profile_snapshot.go`)**: Maintains a bounded process-wide `sync.RWMutex`-guarded LRU cache (`maxCachedModels = 2`) keyed by `(filepath.Clean(path), size, modNano)`. Repeated scrapes reuse immutable `*Model` weights in memory, replacing a file invalidates stale revisions for that path, and switching across distinct model paths evicts the least-recently-used entry. Config bootstrap (`BootstrapAPI`, `BootstrapAPIWithOpts`), hot-reload (`prepareReload`), and profile snapshot initialization (`newMatcherFromAPIConfigStrict`) construct and validate the matcher upfront so missing or malformed model paths report explicit errors at configuration load time; when replacing a model file on disk at runtime, trigger a config reload (or restart) to validate and warm the new weights upfront.
- **Buffer pooling (`bertScratch`, `quantScratch`)**: Per-inference float activations (`scratchPool`) and quantized activation buffers (`quantPool`) are rented from `sync.Pool` and reused across calls, keeping per-prediction heap allocations around `~245 KB/op`.

## CPU Acceleration

Profile analysis shows dense `matMulQ8` linear projections and scalar transcendental activations (`math.Erf` in GELU, `math.Exp` in softmax) account for the bulk of runtime compute. Inference combines three layers of optimization:

1. **Dynamic W8A8 activation quantization & bounded worker tiling (`matMulQ8`, `matMulQ8RowsW8A8`)**: Matrix work (`seq * outDim * in >= 1_000_000`) is partitioned by output rows across up to `min(GOMAXPROCS, 4)` goroutines when a single `Predict` call runs at a time, switching to single-worker `matMulQ8` when `activePredicts` indicates multiple concurrent `Predict` callers to avoid CPU oversubscription. Each inner loop processes 4 sequence tokens simultaneously (`dotU7I8x4`) so each `int8` weight row is loaded once across 4 activation vectors. When integer SIMD is active (`useW8A8`), `quantizeRowsU7` quantizes each input activation row dynamically to asymmetric `uint8` values in `[0, 127]` (`xMin`, `scale = (xMax - xMin)/127`), guaranteeing that adjacent `int16` partial sums stay within `[-32512, +32258]` and avoiding `int16` saturation overflow; output reconstruction folds back `(xMin * float32(RowSums[oc]) + scale * float32(dot)) * wScale + bias[oc]`.
2. **Fast single-precision activations (`fastExpF32`, `applyGELU`)**: Attention softmax and feed-forward GELU use a range-reduced degree-5 polynomial `fastExpF32` and a single-precision rational `erf` approximation matching `math.Erf` within `1e-5`.
3. **Architecture-specific SIMD kernels**:
   - **`amd64` (`kernels_amd64.go`, `kernels_amd64.s`)**: Runtime feature detection via `golang.org/x/sys/cpu` selects W8A8 AVX2 (`cpu.X86.HasAVX2` -> `dotU7I8x4AVX2` / `dotU7I8x1AVX2`), issuing 32-way `VPMADDUBSW` + `VPMADDWD` + `VPADDD` integer multiply-adds across unrolled loops with scalar tails. W8A32 `AVX2+FMA` kernels (`dotQ8x4AVX2` / `dotQ8x1AVX2`) remain available alongside the scalar fallback for parity testing and legacy paths.
   - **`arm64` (`kernels_arm64.go`, `kernels_arm64.s`)**: On ARMv8.2+ CPUs with dot-product instructions (`cpu.ARM64.HasASIMDDP`), `useW8A8` selects `dotU7I8x4SDOT` / `dotU7I8x1SDOT` using `SDOT Vd.4S, Vn.16B, Vm.16B` (`u in [0, 127]` shares identical signed/unsigned representation) with `VADDV` horizontal reduction. ARMv8.0 CPUs fall back cleanly to the W8A32 NEON/ASIMD kernels (`dotQ8x4NEON` / `dotQ8x1NEON` with `VSXTL`/`VSXTL2`, `VSCVTF`, and `VFMLA`).
   - **Portable fallback (`kernels_generic.go`, `ops.go`)**: Pure-Go `dotQ8x1Scalar` / `dotQ8x4Scalar` and `dotU7I8x1Scalar` / `dotU7I8x4Scalar` execute when building with `-tags purego`, targeting other architectures, or running on x86-64 CPUs using baseline ISA extensions.

On `Intel(R) Xeon(R) CPU E3-1270 v6 @ 3.80GHz`, W8A8 AVX2 + fast GELU acceleration lowers single-file `BenchmarkPredict` latency from `~322.7 ms/op` (scalar) and `~69.2 ms/op` (W8A32 AVX2+FMA) to **`~43.8 ms/op`** (`~7.4x` total speedup; `52.0 ms/op` on a single core), achieving `98.56%` exact match on the 2,500-sample out-of-distribution suite and 50/50 exact decoded IDs/spans on golden reference vectors.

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
