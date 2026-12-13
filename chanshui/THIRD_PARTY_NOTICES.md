# Third-Party Notices

This project contains code, model references and captured model outputs from several sources. The MIT license in `LICENSE` applies to this project's code; it does not relicense third-party data, model names or dependencies.

## Dubias numeric bank and detector

The numeric references, shared detector weights and adapted Go scoring functions come directly from [Ikaleio/dubias](https://github.com/Ikaleio/dubias/tree/dbd87fdc57e20a7f4409e54f24009154968ee680) (formerly lm-detector), under the MIT license retained in `data_ref/LM_DETECTOR_LICENSE`. The pinned commit and input digests are in `data_ref/provenance.json`. `scripts/sync-bank.cjs` drops `models[].frequency_references`, and `scripts/convert_bank.py` maps IDs to the established Hub names. The runtime uses the embedded `internal/fingerprint/shared_detector.bin` and local scoring code. Each model's `sources` field records third-party channels. Calibration applies to the reference candidates only and does not establish the identity of a live provider.

## ModelTrace numeric baselines

The previous ModelTrace bank (commit `6cd4a8ff0f3f4e49d6d6969dd2fbadfa1569fde2`) is kept only as test data in `internal/fingerprint/testdata/modeltrace-unified-bank.json`, so the Go port is still checked against ModelTrace `fingerprint.py` output. It is no longer embedded.

## DeepSeek samples

The dated `DeepSeek-V4.1-Flash-0910` and `DeepSeek-V4.1-Flash-1017` captures were made through `https://api.deepseek.com` with the request name `deepseek-flash`. They remain under `data_ref/captures/` as capture records and are no longer embedded; the bank uses Dubias's DeepSeek references. The dated names are capture labels, not an official version claim by the API. See `docs/deepseek-fingerprint-2026-10-05.md`.

## Grok samples

The Grok 4.6/4.7 captures under `data_ref/captures/` were made through a third-party gateway, not an official xAI endpoint. They are capture records only and are not embedded. See `docs/grok-fingerprints-2026-10-05.md`.

## Dependencies

Go dependencies are listed in `go.mod` / `go.sum`; frontend dependencies are listed in `web/package.json` / `web/package-lock.json`. Each dependency remains under its own license. Review those licenses before distributing a bundled release.

## Trademarks

Claude, GPT, OpenAI, DeepSeek, Grok, xAI, Gemini, GLM, Unity, Unreal and other names are trademarks of their respective owners. This project is not affiliated with or endorsed by those owners.

## No warranty

Model fingerprints, cache measurements, tool/web checks and scores are evidence, not guarantees of a provider's identity, quality or legality. See `LICENSE` and `SECURITY.md`.

## TransitHub distribution attribution

The referenced ModelTrace revision `d4131b30243dfa05e70180b5eedde742103f1d73` declares MIT. Its original copyright and permission notice is retained in `data_ref/MODELTRACE_LICENSE`; the lm-detector notice is retained in `data_ref/LM_DETECTOR_LICENSE`. This does not change the other source notices above or claim ownership of model outputs.

## Codex prompt references

The public Codex templates in `internal/hub/prefixcheck/library` are from OpenAI Codex (Apache License 2.0). The 6.3 Astra template was taken from the local Codex 0.177.3 and 0.177.4 model catalogs and verified against the [public 0.177.3 release](https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/models-manager/models.json). Leading and trailing whitespace were removed before token counting. Earlier templates came via Sub2API revision `be00b83e3`. Both 6.2 templates were also verified against the local catalogs. The manifest identifies the placeholder separately. See `data_ref/CODEX_LICENSE` and `data_ref/CODEX_NOTICE`.

## Offline tokenizer

`github.com/pkoukk/tiktoken-go` and `github.com/pkoukk/tiktoken-go-loader` are MIT-licensed. The latter embeds OpenAI tiktoken vocabulary files.
