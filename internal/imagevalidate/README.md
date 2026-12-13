# Bounded image validation

[`metadatafetch.Client.FetchImage`](../metadatafetch/README.md) calls `Validate`
before returning bytes. Callers must supply positive encoded byte, dimension,
and pixel budgets. `MaxEncodedBytes` must be less than `math.MaxInt64`.
`Validate` reads at most the encoded budget plus one byte. It probes JPEG, PNG,
or WebP headers, checks dimensions
and pixels without multiplication overflow, fully decodes with the selected
codec, and checks decoded dimensions against the header. Other formats are
rejected. It does not install GIF support or change the existing image proxy's
AVIF/APNG response behavior.

Context cancellation is checked during reads and before and after decoding.
Go codecs cannot be interrupted during CPU work, and arbitrary blocking Reader
implementations must supply their own cancellation/deadline behavior. Callers
must also bound concurrency and network reads.

`testdata/gopher.webp` comes from `golang.org/x/image` v0.45.0's
`testdata/gopher-doc.1bpp.lossless.webp`. See [the license](testdata/LICENSE).
