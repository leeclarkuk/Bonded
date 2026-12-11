# Releasing

Push a tag, and the [release workflow](../.github/workflows/release.yml)
publishes everything:

```sh
git tag -a v0.1.0 -m v0.1.0 && git push origin v0.1.0
```

| What | Where |
|---|---|
| `bonded` archives for Linux, macOS and Windows (amd64, arm64), with `checksums.txt` | the GitHub release, by GoReleaser |
| the container image, for linux/amd64 and arm64, running `bonded controller --in-cluster` | `ghcr.io/leeclarkuk/bonded:VERSION`, and `latest` for releases that aren't prereleases |

A tag with a `-`, such as `v0.2.0-rc.1`, is a prerelease: GoReleaser
marks its GitHub release as one, and it gets an image but not `latest`.
Tags with build metadata, such as `v1.2.0+build.7`, can't be released,
because image tags can't hold a `+`: the workflow refuses them before
publishing anything.

Before tagging, check the configuration and build what would be
released, with the GoReleaser version the workflow uses:

```sh
go run github.com/goreleaser/goreleaser/v2@v2.20.3 check
go run github.com/goreleaser/goreleaser/v2@v2.20.3 release --snapshot --clean --skip=docker
```
