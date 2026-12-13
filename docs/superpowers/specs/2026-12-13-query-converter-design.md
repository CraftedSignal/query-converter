# Public SIEM query converter

Approved in conversation: GitHub Pages + browser WASM + Cloud Run reporting; minimal live two-editor UI, warnings/errors, marketing footer, explicit reporting and no draft uploads. Infrastructure is Terraform. Later requirements add performance/security, blocking WAF and invisible bot scoring with no challenge overlay.

## Architecture and approaches
Pure static conversion is retained; Firebase and server-side conversion were rejected in favor of a public CraftedSignal repository and GitHub Pages. GCP serves only failure reporting. Root owns integration and UI; independent workers own the Go conversion engine and reporting infrastructure.

## Interface
Small CraftedSignal header and title, source and target language selectors, two equal-height editors, target Copy, a compact diagnostics region and Report issue. Mobile stacks the editors. A single footer promotes CraftedSignal. Source is a labeled textarea; target is read-only. Distinguish loading, editing, success, warnings, incomplete, unsupported, failure, and report acknowledgement. Stale results never enable Copy or Report. No editor data in URL, browser persistence, analytics or page logs.

## Engine contract
`convertQuery(JSON string) -> JSON string` exported by the Go WASM main package. Input: `{id:number,source:Language,target:Language,query:string}`. Languages: `sigma,kql,eql,spl,fql,leql`. Output: `{id:number,status:Status,output:string,diagnostics:Diagnostic[],reportable:boolean,versions:Record<string,string>}`. Status: `empty,success,warning,incomplete,unsupported,error`. Diagnostic: `{severity:'info'|'warning'|'error',code:string,message:string,line?:number,column?:number}`. UI input max 16 KiB UTF-8. Module is lazy loaded once in a worker. Debounce 250 ms; generation IDs discard superseded responses; a 3 s worker deadline permits termination and reload. Parser budgets stay enabled. Same-language input is still validated.

Engine source adapters consume authoritative typed expression trees and refuse incomplete best-effort projections. Support a bounded filter subset with explicit limitations; preserve grouping and literal kind. Emit target syntax, then validate emitted syntax. Never drop unsupported pipeline, aggregation, temporal, modifier, case/null/missing-value behavior silently. Surface data-source/schema mapping caveats. Source version pins are committed.

## Reporting contract
POST `/v1/reports`, body `{schemaVersion:1,source:Language,target:Language,query:string,status:'error'|'unsupported',diagnostics:Diagnostic[],versions:Record<string,string>,consent:true,completed:true,requestId:string}`; invisible bot token in `X-Bot-Token`. Server overwrites identity/time/fingerprint and limits payload, languages, diagnostic counts, text lengths and key sets. It never trusts a browser verdict about completeness: conservative unfinished-source checks are required on server as well. Unknown completeness remains local. Reports require an immutable preview snapshot and explicit completion/sharing checkbox; changing source/language invalidates the preview. No automatic retries or query uploads. Server-side dedupe and bounded rate limits avoid noise. Raw reports are private, restricted, and time limited. No query in URL, access logs, error responses, or monitoring labels.

## Edge and deployment
Cloud Armor in blocking mode fronts Cloud Run through an HTTPS load balancer; Cloud Run ingress prevents bypass through run.app. Invisible score-only bot assessment denies low-score/invalid tokens without a challenge page. Never issue CAPTCHA redirects/overlays. Scope bot scripts to explicit report interaction; conversion has no external script dependency. Terraform manages repository/Pages configuration, service identities, runtime image pin, domain/edge/WAF/bot key, log bucket/sink and permissions. Reuse an existing compatible load balancer if possible; document fixed edge costs before any apply. Public frontend CI has no production cloud credentials; keep existing private-repository trust unchanged.

## Validation
Engine authored positive/negative conversion fixtures, semantic boundary cases, and Go/WASM build; frontend concurrency, UTF-8 limits, zero automatic requests, reporting snapshot/consent/incomplete controls; collector actual HTTP tests for origins, bot failure, limits, rejection, dedupe and logs; Terraform fmt/validate/plan and edge bypass tests; browser desktop/mobile and offline-reporting behavior; independent frozen review. No existing parser source changes or corpus re-audits.
