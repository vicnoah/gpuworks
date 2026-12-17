# ADR 0139: A callable template may declare its own interfaces, which the gateway forwards by route without reading; every deployment also has an address by path, `/serve/<served name>/`

Date: 2026-12-10 · Status: Accepted

## Background

The gateway has one entry: `/v1/*`. A request picks its deployment by the body's `model`, `?model=` or `X-GPUWorks-Model`, and its path goes unchanged to the instance's API port; only `/v1/tokenize` and `/v1/detokenize`, two auxiliary routes written in code, rewrite the upstream path (`proxy/auxiliary.go`). A template's `api.operations` picks operations from the registry, `endpoint` may only take a path that operation allows, and the registry comment said "templates cannot inject arbitrary routes".

Users' images vary widely. A time-series anomaly detection service serves `POST /api/v4/bianque-inference`, `/api/v4/bianque-threshold`, `/api/v2/bianque-escape` and so on: paths outside `/v1`, and no health endpoint. The only way to put it behind the gateway was another mapping process in the container that listens on the port the platform gives, maps `/v1/bianque-*` onto the real paths and starts the real service. The problems:

1. The mapping layer holds a fixed host port (host networking), so two instances on one node, or the old and new instance of a rolling update, collide on it.
2. Every template copies about 200 lines of HTTP forwarding (buffering the body, chunked encoding, hop-by-hop headers).
3. Readiness wants 200 from the health path, so a service without a health endpoint has to fake one in the mapping layer, or only check the port.
4. The request body has no `model` field (the service's own `model_name` is a business parameter), so callers must add `X-GPUWorks-Model`, and must prefix every path with `/v1`; the original service's SDKs and scripts cannot be used as they are.

An existing defect came up as well: the gateway rewrote `priority` (to the gateway's priority value, 0 without priority scheduling) and `kv_transfer_params` (to null) in **any** JSON request body. Both mean something to vLLM and SGLang, but a callable service whose business field happens to be called `priority` (a ticket or alert level) had it silently set to 0.

## Decision

1. **A callable template may declare its own interfaces in `api.routes`.** Each route has a `name` (unique in the spec, lower_snake), a `path` (what clients call), an `upstream` (the engine path, the `path` when omitted) and `methods` (`[POST]` when omitted). A `path` ending in `/*` is a prefix route: the rest of the request path is appended to the `upstream` prefix. Validation lives in `inferenceapi.NormalizeContract` alone:
   - Paths hold only characters a URL path carries unescaped (not `$` or `!`, as examples put the URL inside shell double quotes), no empty, `.` or `..` segment, no `?` or `#`; `*` only as a trailing `/*`; `path` and `upstream` are both prefixes or neither.
   - Paths and names do not repeat within a spec; an exact route cannot take a path the platform gives a meaning to (the registry's operation paths, `/v1/models`, `/v1/files`, `/v1/batches`, `/v1/key`, the auxiliary routes, `/v1/responses`, `/v1/messages`, and the asynchronous and batch paths below them). A prefix route never matches those paths at run time either, so `/*` does not turn a platform path into opaque traffic.
   - Matching order: an exact route first, else the longest prefix route.
   - Only `engine: callable` declares routes (checked in `inferencecatalog`). The interfaces of vLLM and SGLang are described by the registry; opening routes to them is a separate decision.
   - **There is no switch to pass an engine through whole**: only declared paths are reachable. Inference engines often have administrative endpoints outside `/v1` (vLLM's `/sleep`, `/collective_rpc`, `/reset_prefix_cache`), and passing everything through would hand them to every holder of an API key. An author who really means every path writes `path: /*`, which a reviewer can see.

2. **An `api` block may hold routes and no operation.** At least one of `operations` and `routes` is non-empty. A deployment with only routes gets no server health check (`CheckOperation` does not pick a route), and is not offered in the Playground or to benchmarks, which depend on a known protocol's inputs and usage figures.

3. **Every deployment also has an address by path: `/serve/<served name>/<path>`.**
   - The served name is one path segment, with a `/` in the name written as `%2F`; that segment picks the deployment, so no model name is needed and a `model` field in the body plays no part in routing. A client changes only its base URL (`http://gateway/serve/bianque`), and the interface paths are exactly the original service's.
   - Under this address the deployment's declared routes and `/v1/...` are reachable; `/v1/...` is handled exactly as on the shared address (usage reading, priority, `model` renaming, auxiliary routes), which gives every deployment an OpenAI base URL of its own. Other paths answer 404 `MODEL_ROUTE_NOT_EXPOSED`, a method the route does not take 405 `METHOD_NOT_ALLOWED` with an `Allow` header, and `/serve/` without a name or without a path after it 404 `ROUTE_NOT_FOUND`.
   - Authentication, tenants and a key's deployment scope are those of `/v1`: the served name is resolved within the key's tenant, and a scoped key reaches only the deployments in its scope.
   - On the shared `/v1` address, routes whose path is under `/v1/` are reachable as well, still by model name.
   - A fixed prefix, rather than templates taking root paths (`/api/v4/...`), for three reasons. What a listener serves must be decided by the path alone: in a cluster, a request forwarded to the leader no longer carries the socket it arrived on (`listenerEntry` in `app/listener.go`), and `serverconfig.FunctionOf` needs only one more prefix for `/serve/`. Root paths would collide with the console's `/api/`, `/kube/`, `/slurm/` and page routes. And different deployments may declare the same path, which only the served name tells apart. Exposing root paths for a client that cannot even change its base URL, or for a service with its own pages that use absolute paths (they break under a prefix), takes a subdomain per deployment told apart by Host, or a dedicated gateway port, which is another decision.

4. **A request on a declared route is opaque traffic.** The gateway picks the replica, waits for a wake, refuses when busy, retries connection failures before an upstream reply, counts it in flight, accounts it by status and records it (with the path the client saw), but:
   - It neither reads nor changes the request body: no `model` rename, no `priority` or `kv_transfer_params`, no request for streamed usage, no chat input check, no preemption replay, and no rename when a retry moves to another replica.
   - It does not change the reply: no rewrite of a `model` in the reply, and the service's own 4xx/5xx come back as sent, not in the gateway's upstream-error envelope.
   - A path or method that no deployment of the name exposes is refused before a replica is chosen or woken; a prefix route does not match a path with a `.` or `..` segment.
   - Usage (tokens) is recorded as unknown, not as 0.
   - Routes are serving behaviour and follow the catalog snapshot the deployment was created with (the `api` of `CatalogSelectionSnapshot`): editing the template does not change a running deployment, updating the deployment does. This differs from `api.request_stats` and `api.metrics`, which are observation and read the template's current value.
   - The route table compiles the routes from each deployment row's snapshot on every rebuild; a snapshot without `"routes"` is not decoded. The request path adds one map lookup and one longest-prefix comparison, and no store read.

5. **Readiness may take any answer as ready: `api.health_probe: responds`.** Any 2xx–4xx from the health path counts as ready, a 5xx or no connection does not. A service without a health endpoint is ready once its HTTP server answers at all, even with 404. This is more reliable than checking the port: services such as gunicorn bind the port first and load their workers later, so a port that accepts connections does not mean anything answers. The value reaches the agent as `ResolvedLaunch.HealthProbe`, and the agent judges with `proto.HealthAnswerReady`. An older agent does not know the field, still wants 200 and would never see the engine ready, so a launch that uses it is scheduled only on agents announcing the `launch.health_probe_responds` capability (`planning.launchAgentCapabilities`, the same rule as `launch.peers_file` and the others).

6. **The gateway owns request body fields only where it gives them a meaning.** It takes over `priority` and `kv_transfer_params` only on requests to registered (non-callable) engines, or on the platform paths listed in decision 1; on a callable engine's other paths, which are its own protocol, fields of these names arrive unchanged. A deployment that runs vLLM inside a callable engine stays protected on platform paths such as `/v1/chat/completions`, where a client cannot state its own priority to jump the queue.

## Consequences

- Templates for services like the one above no longer need a mapping process: the service listens on `${GPUWORKS_API_PORT}` directly, the template writes `api.routes` and `health_probe: responds`, and clients call `/serve/<served name>/api/v4/...`. The fixed host port and its collisions go away with it.
- The contract JSON in `inference_specs.api_contract` and in deployment snapshots gains two keys, `routes` and `health_probe`. The contract stays an opaque snapshot read and written whole, of the one Go type `inferenceapi.Contract`; old data without the two keys reads and behaves as before (`TestStoredContractWithoutRoutesReadsUnchanged`).
- `/serve/` becomes a path prefix reserved for the gateway, and console pages cannot use it (pinned by `serverconfig.TestFunctionOfRoutesPaths`).
- Request records carry the path but no route name field yet; monitoring by route, a generic HTTP page in the Playground and multiple ports (`api.ports`) are left to later decisions.
- An engine's non-platform paths under `/v1/` were already passed through for any key, and still are: an undeclared `/v1/...` path on the shared address is passed through as before. The deployment address does not widen what is reachable (outside `/v1`, only declared routes).

<!-- translation-source-sha256: 381ca1c73158e494add29a0c960d59f1d63b4c3edb01e3806add75d6e0d90e4e # ADR 0139: A callable template may declare its own interfaces, which the gateway forwards by route without reading; every deployment also has an address by path, `/serve/<served name>/` -->

<!-- translation-source-sha256: d618bb3de400fa8b01f6afbf885c4c7c88a9751f33593f68ed809859890fbf68 ## Background -->

<!-- translation-source-sha256: 20148659435a6f96e5599c2c6ef3265d843322f7b5b187a0c8912c89345f651e ## Decision -->

<!-- translation-source-sha256: b5da8c058691e6034a86afa4c757ca0f665d01f8d1b0522296888dbd6822a600 ## Consequences -->
