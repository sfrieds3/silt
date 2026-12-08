# Changelog

## [0.6.0](https://github.com/sfrieds3/silt/compare/v0.5.0...v0.6.0) (2026-12-08)


### Features

* **ingest:** parse appended transcript lines incrementally ([#12](https://github.com/sfrieds3/silt/issues/12)) ([853292d](https://github.com/sfrieds3/silt/commit/853292d303a2f7cfa279fc8c8d2f9145e7028f84))


### Bug Fixes

* keep local sources when a config only adds remotes ([#51](https://github.com/sfrieds3/silt/issues/51)) ([9ddd255](https://github.com/sfrieds3/silt/commit/9ddd25551a2a36ec4b148be759f7bee8b3dca19b))

## [0.5.0](https://github.com/sfrieds3/silt/compare/v0.4.0...v0.5.0) (2026-12-08)


### Features

* add regex grep over event text ([#13](https://github.com/sfrieds3/silt/issues/13)) ([e327120](https://github.com/sfrieds3/silt/commit/e327120b02b80beba1e20c78e4b26a579f4fbe8a))


### Bug Fixes

* report malformed transcript lines and unify source globs ([#11](https://github.com/sfrieds3/silt/issues/11)) ([436e62d](https://github.com/sfrieds3/silt/commit/436e62d89ca69cc98c9d6f845bf32c17078469f3))

## [0.4.0](https://github.com/sfrieds3/silt/compare/v0.3.0...v0.4.0) (2026-12-08)


### Features

* show live progress while indexing ([#8](https://github.com/sfrieds3/silt/issues/8)) ([c9ea840](https://github.com/sfrieds3/silt/commit/c9ea840b1d3e868c8ffc28a828f512f3c70a842e))

## [0.3.0](https://github.com/sfrieds3/silt/compare/v0.2.0...v0.3.0) (2026-12-08)


### Features

* index agent transcripts for full-text and SQL search ([b12f631](https://github.com/sfrieds3/silt/commit/b12f631ca381f0a44f59c9d1d77a5bbd1d1f2ccb))
* index Pi subagent runs by default ([0537190](https://github.com/sfrieds3/silt/commit/0537190c546826b5de550d80b0a50125f85b49b0))
* readable per-source sync summary ([439ccd4](https://github.com/sfrieds3/silt/commit/439ccd4b1d9d6c39328713a79cb95c5d19abe854))
* SILT_EXCLUDE and non-blocking first index in mcp --refresh ([42ba225](https://github.com/sfrieds3/silt/commit/42ba225983a282237ee326bdf7a5625ac23822a6))
* sync default agent locations on remotes ([ce2b49d](https://github.com/sfrieds3/silt/commit/ce2b49d4826188470bff4d32ebd265656b1c7a6e))


### Bug Fixes

* keep every file's events when a session spans files ([#7](https://github.com/sfrieds3/silt/issues/7)) ([fc88ecb](https://github.com/sfrieds3/silt/commit/fc88ecb29cda7c100a9b0a124e0e8337a53ed7b5))
* serialize indexers with a lock and replace files atomically ([00575bc](https://github.com/sfrieds3/silt/commit/00575bc1fa69587156f4a7990e54d5bfd11a6049))

## [0.2.0](https://github.com/sfrieds3/silt/compare/v0.1.0...v0.2.0) (2026-12-08)


### Features

* readable per-source sync summary ([317bb06](https://github.com/sfrieds3/silt/commit/317bb06c9cf396a14ffcc78d5043cdf3c0419d4b))
* readable per-source sync summary ([062c196](https://github.com/sfrieds3/silt/commit/062c1961d8f236e87789749415bbef94f58eaa7f))
* sync default agent locations on remotes ([1f8dcdb](https://github.com/sfrieds3/silt/commit/1f8dcdbb24ed3ea9e4b980155440ce0544835096))
* sync default agent locations on remotes ([4c7af07](https://github.com/sfrieds3/silt/commit/4c7af07988c91002bdf1a463602ecc80a49fa8a1))

## 0.1.0 (2026-12-08)


### Features

* index agent transcripts for full-text and SQL search ([b12f631](https://github.com/sfrieds3/silt/commit/b12f631ca381f0a44f59c9d1d77a5bbd1d1f2ccb))
* index Pi subagent runs by default ([0537190](https://github.com/sfrieds3/silt/commit/0537190c546826b5de550d80b0a50125f85b49b0))
* SILT_EXCLUDE and non-blocking first index in mcp --refresh ([42ba225](https://github.com/sfrieds3/silt/commit/42ba225983a282237ee326bdf7a5625ac23822a6))


### Bug Fixes

* serialize indexers with a lock and replace files atomically ([00575bc](https://github.com/sfrieds3/silt/commit/00575bc1fa69587156f4a7990e54d5bfd11a6049))
