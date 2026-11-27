# sense-deps

Pinned copies of the native runtime libraries that
[go-bumbu/sense](https://github.com/go-bumbu/sense) downloads on first use:
ONNX Runtime and llama.cpp. sense tries these copies first and the upstream
release second, so an upstream release that disappears does not break builds.

The binaries are not in git. They are files attached to this repo's
[releases](https://github.com/go-bumbu/sense-deps/releases). Git holds only
`assets.json`, which lists every file with its source and digest, the tool
that rebuilds and checks them, and the licences.

## What is here

| Release | Files | Source |
|---|---|---|
| `onnxruntime-v1.31.1` | Linux x64, Linux arm64, macOS arm64, Linux x64 CUDA 13 | Repackaged from Microsoft's signed NuGet packages |
| `llama.cpp-b11429` | Linux x64 (CPU, Vulkan, CUDA 13.4), Linux arm64 Vulkan, macOS arm64 | Upstream release files, byte for byte |
| `llama-cpp-builder-v0.6.0` | Linux arm64 CPU | Upstream release file, byte for byte |

A file's address is
`https://github.com/go-bumbu/sense-deps/releases/download/<release>/<file>`,
and each release has a `SHA256SUMS`.

### Why ONNX Runtime is repackaged

Microsoft's GitHub repository, and with it the release tarballs, has
returned 404 since 2026-11-17. The same libraries are in Microsoft's NuGet
packages, which are signed by Microsoft and NuGet.org:

- `Microsoft.ML.OnnxRuntime` 1.31.1, the CPU builds
- `Microsoft.ML.OnnxRuntime.Gpu.Linux` 1.31.1, the CUDA build

Both were published on 2026-10-28.

`go run . build` takes the libraries out of those packages unchanged and
puts them in a tarball with the layout of the upstream release:

- `lib/libonnxruntime.so.1.31.1` and its symlinks
- `LICENSE`, `ThirdPartyNotices.txt` and `VERSION_NUMBER`

The archive is new, so its digest is not the upstream tarball's. The CUDA
build is CUDA 13, because the NuGet package has no CUDA 12 build.

## Rebuild and check

```sh
go run . build    # fetch the sources, check their digests, write dist/<release>/
go run . verify   # download every published file and check it against assets.json
```

`build` refuses any source that does not match its pinned digest:

- the upstream `sha256` for copied files
- the NuGet package's `sha512` for repackaged ones

A repackaged file must rebuild to its pinned `sha256`. With the same Go
release the output is the same bytes on every run.

## Add or bump a version

1. Edit `assets.json`: add a release, or change the URLs and digests.
   - For a copied file, take the `sha256` from the upstream release.
   - For a NuGet package, take the `sha512` from its NuGet catalog entry.
2. Run `go run . build -pin`. It writes the digest of each new repackaged
   file into `assets.json`.
3. Publish the release, then run `go run . verify`:

   ```sh
   gh release create <release> dist/<release>/* --title "<title>" --notes "<notes>"
   go run . verify
   ```

4. Point sense at the new files.

## Licences

The files are redistributed under their own licences, both MIT:

- **ONNX Runtime:** Microsoft. See `LICENSES/onnxruntime-LICENSE` and
  `LICENSES/onnxruntime-ThirdPartyNotices.txt`; each tarball carries both.
- **llama.cpp:** the ggml authors. See `LICENSES/llama.cpp-LICENSE`.
