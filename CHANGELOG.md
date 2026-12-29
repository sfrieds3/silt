# Changelog

## [0.13.0](https://github.com/sfrieds3/silt/compare/v0.12.0...v0.13.0) (2026-12-29)


### Features

* **skill:** add silt skill to install the agent skill ([#105](https://github.com/sfrieds3/silt/issues/105)) ([3458d13](https://github.com/sfrieds3/silt/commit/3458d134f8dab56a10ece204df2ea6ee2993a8e4))

## [0.12.0](https://github.com/sfrieds3/silt/compare/v0.11.1...v0.12.0) (2026-12-28)


### Features

* **index:** reconcile moved and copied transcripts ([#102](https://github.com/sfrieds3/silt/issues/102)) ([e834638](https://github.com/sfrieds3/silt/commit/e83463892a9d2611bdfcf6dad942750bd3ec84f5))

## [0.11.1](https://github.com/sfrieds3/silt/compare/v0.11.0...v0.11.1) (2026-12-22)


### Bug Fixes

* **cli:** correct the top-level help ([#100](https://github.com/sfrieds3/silt/issues/100)) ([879cc7b](https://github.com/sfrieds3/silt/commit/879cc7bb7696b32d303ec7b2da97732ebd2c225b))

## [0.11.0](https://github.com/sfrieds3/silt/compare/v0.10.0...v0.11.0) (2026-12-15)


### Features

* **mcp:** cap tool results and default search to a small page ([#97](https://github.com/sfrieds3/silt/issues/97)) ([63d20e4](https://github.com/sfrieds3/silt/commit/63d20e479c42e564b29be18a077934e229423c79))

## [0.10.0](https://github.com/sfrieds3/silt/compare/v0.9.0...v0.10.0) (2026-12-11)


### Features

* **cli:** add Zsh completion ([#94](https://github.com/sfrieds3/silt/issues/94)) ([1a18457](https://github.com/sfrieds3/silt/commit/1a1845767cb7f68ad6da47cbffcb7153e5452f3d))

## [0.9.0](https://github.com/sfrieds3/silt/compare/v0.8.0...v0.9.0) (2026-12-11)


### Features

* **mcp:** append next-step hints to common tool errors ([#90](https://github.com/sfrieds3/silt/issues/90)) ([b6a4ffd](https://github.com/sfrieds3/silt/commit/b6a4ffd3235694e5e200d5f07af249e548f3fbb3))
* **query:** show a per-hit ranking breakdown in search output ([#91](https://github.com/sfrieds3/silt/issues/91)) ([52c33c0](https://github.com/sfrieds3/silt/commit/52c33c0a55655038ae5a05ddc2aeb9faf752efe5))

## [0.8.0](https://github.com/sfrieds3/silt/compare/v0.7.0...v0.8.0) (2026-12-10)


### Features

* **adapter:** keep the tail when truncating long text ([#85](https://github.com/sfrieds3/silt/issues/85)) ([144cfad](https://github.com/sfrieds3/silt/commit/144cfad2eb5b4df542c0c366f51eb12a6ed3eb45))
* include models and last prompt in session rows ([#86](https://github.com/sfrieds3/silt/issues/86)) ([e67902c](https://github.com/sfrieds3/silt/commit/e67902c4b9fbf5c4d6d1add3e9a448e1871f1d0f))
* **mcp:** compact tool output to cut input tokens ([#88](https://github.com/sfrieds3/silt/issues/88)) ([64e5c26](https://github.com/sfrieds3/silt/commit/64e5c269258d7d981456796dddfded2127b515a6))
* **query:** collapse near-duplicate search hits ([#87](https://github.com/sfrieds3/silt/issues/87)) ([4d855c3](https://github.com/sfrieds3/silt/commit/4d855c30ab5a606099e36da760f17aab4a803b44))


### Bug Fixes

* **mcp:** restore raw transcript access through silt_sql raw() ([#83](https://github.com/sfrieds3/silt/issues/83)) ([8faa139](https://github.com/sfrieds3/silt/commit/8faa13912613bbb2296c59638390f56fe622de22))

## [0.7.0](https://github.com/sfrieds3/silt/compare/v0.6.0...v0.7.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* **mcp:** fold silt_sessions and silt_read into silt_sql recipes ([#77](https://github.com/sfrieds3/silt/issues/77))

### Features

* add export for Markdown session digests ([#60](https://github.com/sfrieds3/silt/issues/60)) ([2a39da9](https://github.com/sfrieds3/silt/commit/2a39da95cf95b11fefc833e970cfbfb9ee4f3040))
* add project and branch summary commands ([#59](https://github.com/sfrieds3/silt/issues/59)) ([6f473ca](https://github.com/sfrieds3/silt/commit/6f473ca1c2fdef6b6ba4c2656094e8a554b3dc04))
* add silt doctor for index and config health ([#56](https://github.com/sfrieds3/silt/issues/56)) ([5852ce4](https://github.com/sfrieds3/silt/commit/5852ce41cc34235291911e6094d97e95a5f3bce4))
* add silt prune for index retention ([#62](https://github.com/sfrieds3/silt/issues/62)) ([d1fb60b](https://github.com/sfrieds3/silt/commit/d1fb60b5f53b75eb861ea7f64f2d55c7d32603ae))
* add silt resume to print the command that reopens a session ([#57](https://github.com/sfrieds3/silt/issues/57)) ([c048fbd](https://github.com/sfrieds3/silt/commit/c048fbd39ef13ea71c67529d4dbb772805a31928))
* add silt tree for session hierarchies ([#50](https://github.com/sfrieds3/silt/issues/50)) ([816875f](https://github.com/sfrieds3/silt/commit/816875f97b2a3fdf222b5d556a4eb03446949a18))
* add SQL views for common agent queries ([#55](https://github.com/sfrieds3/silt/issues/55)) ([b366ce1](https://github.com/sfrieds3/silt/commit/b366ce190eaef145d8cc94ba7010db25fa5164f4))
* add tool, model, branch, and cwd filters ([#58](https://github.com/sfrieds3/silt/issues/58)) ([bbdb9ff](https://github.com/sfrieds3/silt/commit/bbdb9ff178d5ede7725b8ed48a541e0ed6e368bb))
* capture token usage and add cost report ([#61](https://github.com/sfrieds3/silt/issues/61)) ([055443f](https://github.com/sfrieds3/silt/commit/055443fb3d683e20ea1d89b182ad63bd65cc7f91))
* **index:** add --dry-run to preview re-indexes and removals ([#72](https://github.com/sfrieds3/silt/issues/72)) ([6474193](https://github.com/sfrieds3/silt/commit/6474193c423b2ce66ce4fa57d9f4ebbb3a90e103))
* **ingest:** index gzip- and zstd-compressed transcripts ([#78](https://github.com/sfrieds3/silt/issues/78)) ([989c25c](https://github.com/sfrieds3/silt/commit/989c25c2b549b69bf769cd531df0b9d6ab0aa912))
* **mcp:** add stats tool, session resources, and workflow prompts ([#63](https://github.com/sfrieds3/silt/issues/63)) ([ac21849](https://github.com/sfrieds3/silt/commit/ac218492b36b70f29bd6a8b7f5dbabfe433f1431))
* **mcp:** fold silt_sessions and silt_read into silt_sql recipes ([#77](https://github.com/sfrieds3/silt/issues/77)) ([746a392](https://github.com/sfrieds3/silt/commit/746a3924b9a53fc73d2af26b36f22655cee610ba))
* **mcp:** make the refresh interval configurable ([#73](https://github.com/sfrieds3/silt/issues/73)) ([c166ff3](https://github.com/sfrieds3/silt/commit/c166ff3892746c8537d1317133bcc101a81da086))
* rerank search hits with role, tool, and recency signals ([#54](https://github.com/sfrieds3/silt/issues/54)) ([20fc6e6](https://github.com/sfrieds3/silt/commit/20fc6e6aca44b76961fc3bd6835b21fd313d49d5))
* **search:** inline surrounding context in search and grep hits ([#64](https://github.com/sfrieds3/silt/issues/64)) ([da1df93](https://github.com/sfrieds3/silt/commit/da1df930b0fded4b836852be015fa9254488faf7))
* **store:** add FTS5 prefix index for prefix queries ([#70](https://github.com/sfrieds3/silt/issues/70)) ([81ed969](https://github.com/sfrieds3/silt/commit/81ed96920e879631a748b680a1b93ccb7852251a))


### Bug Fixes

* **smoke:** merge the duplicated MCP tool loop ([#80](https://github.com/sfrieds3/silt/issues/80)) ([ad052b4](https://github.com/sfrieds3/silt/commit/ad052b41a9f08bd6c9fddb989a9da158adc26b44))
* **store:** check schema and freshness on read-only opens ([#69](https://github.com/sfrieds3/silt/issues/69)) ([70b8ab1](https://github.com/sfrieds3/silt/commit/70b8ab1bcf3206305cc210659e86dbbebba4ee00))
* **store:** reset a mismatched index schema before applying the current one ([#68](https://github.com/sfrieds3/silt/issues/68)) ([b83ab78](https://github.com/sfrieds3/silt/commit/b83ab785bc3ad71ff03e256e4c2d3004073cf7c9))


### Performance

* merge FTS segments after an indexing pass ([#53](https://github.com/sfrieds3/silt/issues/53)) ([ac0efeb](https://github.com/sfrieds3/silt/commit/ac0efebd5e11b7e90ba1f84d20e4d72adea0ed4c))
* **query:** collapse search fallback into one OR pass ([#71](https://github.com/sfrieds3/silt/issues/71)) ([13a1f58](https://github.com/sfrieds3/silt/commit/13a1f5843e12dfeb5f7d287c8feaad8d3845deca))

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
