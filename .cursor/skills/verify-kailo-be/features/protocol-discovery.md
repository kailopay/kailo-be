# Protocol discovery

Protocol discovery lets a Stellar wallet read deposit and withdraw limits, quote metadata, and demo federation names without signing in.

## Sub-features

- `sep24-info` returns the configured delivery asset limits and fee fields.
- `sep38-info` lists IDR delivery methods and the delivered asset.
- `federation-demo` resolves documented demo names and rejects other domains.

## How to get to it (user POV)

- `GET /sep24/info`
- `GET /sep38/info`
- `GET /federation?q=alice*kailopay`

## Driving it with Playwright

Preconditions:

- The API is healthy at `http://127.0.0.1:8080`.
- `.cursor/skills/verify-kailo-be/scripts/doctor.sh` reports ready.

- **SEP-24 info.** Request deposit metadata. Run `cd e2e && pnpm exec playwright test tests/api.spec.ts -g "/sep24/info"`. Status `200`. Native delivery advertises `deposit.XLM`; KXLM mode advertises `deposit.KXLM`.
- **SEP-38 info.** Request quote metadata. Run `cd e2e && pnpm exec playwright test tests/api.spec.ts -g "/sep38/info"`. Status `200` and IDR delivery methods include `xendit`.
- **Federation match.** Resolve the demo name. Run `cd e2e && pnpm exec playwright test tests/api.spec.ts -g "federation resolves"`. Status `200`, memo `fed-alice`, CORS `*`.
- **Federation miss.** Resolve `alice*evil.example` in the same spec. Status `404`.
- **Proof.** Keep the Playwright output and the JSON bodies from those requests.

## Gotchas

- Native XLM mode and KXLM mode advertise different deposit assets. The spec derives the asset from `/sep24/info`.
- Federation only documents demo names. A 404 for another domain is the expected result.
