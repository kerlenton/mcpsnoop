# Releasing

Pushing a version tag starts the [release workflow](.github/workflows/release.yml). GoReleaser publishes GitHub archives and checksums first. The npm job packages the same binaries. The Marketplace listing is a separate manual step.

[Stable release](#stable-release) · [npm](#npm) · [Prereleases](#prereleases) · [Marketplace](#github-marketplace) · [Site](#landing-page)

## Stable release

Choose a full stable tag under the [versioning policy](CONTRIBUTING.md#versioning). Start with a clean checkout. Set `TAG` to the **new** tag before running these commands.

```bash
git switch main
git pull --ff-only
git status --short
make release-prep TAG="${TAG:?Set TAG to the next stable release tag}"
git diff
make check
```

Review the complete diff. The [Makefile](Makefile) updates references in the README, CI and debugging guides, agent skill, `action.yml` and both plugin manifests. The action uses the full tag. The npm example and plugin versions omit the leading `v`.

After review, publish the matching tag promptly so readers can use the new examples.

```bash
git commit -am "docs: point at ${TAG:?Set TAG first}" &&
git push origin main &&
git tag "$TAG" &&
git push origin "$TAG"
```

Confirm the release contains the archives and `checksums.txt`. Check the npm job and publish the [Marketplace listing](#github-marketplace).

## npm

Six platform packages carry one binary each. The `mcpsnoop` launcher depends on them and ships last. npm selects the appropriate optional dependency using `os` and `cpu`. Installation works with `--ignore-scripts`.

The workflow verifies all six archives against the published checksums, uses `npmpack -print-order` for publication order and requests provenance. It uses Node.js 24 and checks for npm 11.5.1 or newer. Each package has a [trusted publisher](https://docs.npmjs.com/trusted-publishers) for this workflow.

### Recover a partial publication

1. Keep the original tag and GitHub Release. Published npm versions cannot be replaced.
2. For a 401 or 404, check all seven publisher settings. Verify `kerlenton/mcpsnoop`, `release.yml`, environment restrictions and publish permissions.
3. Run the release workflow manually with the original `tag` input. The manual path runs the npm job alone and skips versions already published.
4. Confirm all six platform packages and the launcher are available under the expected dist-tag.

### Inspect packages locally

Set `TAG` to an existing release. These commands download the assets and build packages locally without publishing.

```bash
gh release download "${TAG:?Set TAG first}" --dir dist --pattern 'mcpsnoop_*' --pattern 'checksums.txt'
go run ./cmd/npmpack -version "$TAG" -dist dist -out dist/npm
```

If you rename the workflow, update every trusted publisher. A new platform package needs an initial publish before publisher configuration. Remove any temporary granular publish token immediately afterwards.

## Prereleases

- Use the form `v1.0.0-rc.1`. The `rc` keyword keeps the tag out of Homebrew stable updates. Keep `make release-prep` and the public examples on the stable version.
- Confirm GitHub marks the release as a prerelease and npm uses `next`. Avoid a prerelease as a package's first publication.
- Treat every publication as permanent. The launcher depends on all six platform packages. Any permitted withdrawal must start with the launcher.
- Use a new commit for the stable release. Review generated notes against the previous stable tag. Set `GORELEASER_PREVIOUS_TAG` in the release job or edit the notes if the range starts at the candidate.
- After publishing the final version, set `TAG` to the stable tag and move `next` to that version for all seven packages.

```bash
for p in $(go run ./cmd/npmpack -print-order); do
  npm dist-tag add "$p@${TAG#v}" next
done
```

## GitHub Marketplace

Edit the published release in GitHub, select **Publish this Action to the GitHub Marketplace** and publish the update. Be ready to complete two-factor authentication. The action resolves pinned tags independently of this listing.

Keep `action.yml` and its `name` unchanged. The listing uses that name, the default branch README and the version selected for Marketplace. The [documentation test](action/tests/docs_test.sh) verifies the action pins, npm example and latest stable tag.

Avoid floating tags such as `v1`. Homebrew can interpret a bare major as a newer release than every `0.x` version.

## Landing page

The [Pages workflow](.github/workflows/pages.yml) publishes only `site/` on changes there or to the workflow itself on `main`. It can also run manually on `main`. No release tag or npm publication is required.
