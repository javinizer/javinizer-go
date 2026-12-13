# NFO Test Data

This directory contains test fixtures and sample files for NFO generation testing.

## Files

- `sample_kodi.nfo` is a Kodi-compatible NFO example.
- `native-black-silence.avi` contains synthetic MJPEG video and silent PCM audio.
  [The native media test](../native_media_contracts_test.go) reads it without FFmpeg.
- [native-black-silence.txt](native-black-silence.txt) records how to regenerate and verify the AVI.

The [NFO parser tests](../parser_test.go) read separate XML fixtures in
[`testdata/nfo`](../../../testdata/nfo).

## Usage

These files can be used in tests for:
- Golden file testing (comparing generated output to expected output)
- XML parsing validation
- Integration test fixtures
- Documentation examples

## Format

All NFO files follow the Kodi NFO specification:
- https://kodi.wiki/view/NFO_files
