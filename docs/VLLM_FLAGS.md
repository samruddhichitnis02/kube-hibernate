# vLLM flags and endpoints used, and how they were checked

Checked against vLLM **0.36.0**: the source at tag `v0.36.0`, its docs, and a running
`vllm/vllm-openai:v0.36.0-x86_64` container.

## Sleep Mode

| Item | Value | Where it was checked |
|---|---|---|
| Server flag | `--enable-sleep-mode` | `docs/features/sleep_mode.md` |
| Needed environment variable | `VLLM_SERVER_DEV_MODE=1` | same; without it the endpoints do not exist |
| Go to sleep | `POST /sleep?level=1&mode=wait` | `vllm/entrypoints/serve/dev/sleep/api_router.py` |
| Wake up | `POST /wake_up` | same |
| Ask for the state | `GET /is_sleeping` returns `{"is_sleeping": bool}` | same |
| Free the CUDA graph buffers too | `--sleep-mode-offload-cudagraph` | `docs/features/sleep_mode.md` |

* Level 1 copies the weights to CPU RAM and drops the KV cache.
* **The default `mode` is `abort`: running requests are cancelled.** The operator always sends
  `mode=wait`, and it only puts idle models to sleep.
* The worker asserts that GPU memory did not grow while it went to sleep
  (`vllm/v1/worker/gpu_worker.py`). Another model that takes memory at that moment could break
  the assertion. The operator therefore runs one sleep or wake at a time.
* vLLM warns that these endpoints must not be exposed. See "Keeping the endpoints private".

## Run:ai Model Streamer

| Item | Value | Where it was checked |
|---|---|---|
| Flag | `--load-format runai_streamer` | `docs/models/extensions/runai_model_streamer.md` |
| Default loader | `--load-format auto` | `vllm/config/load.py` |
| Python package | `runai-model-streamer`, already in the official image | `docker/Dockerfile` |
| Tuning | `--model-loader-extra-config '{"concurrency":16}'` (not used here) | same docs page |

## Rust API server

`vllm-rs serve` starts the same Python engine behind a Rust HTTP server. It has the same sleep
endpoints. It is used here because it needs less RAM than the Python API server.

## Log lines used for the cold-start phases

| Phase ends at | Log line |
|---|---|
| Container start | `KH_PHASE container_started`, printed by the pod command |
| Weight loading | `Model loading took X GiB memory and Y seconds` (Y gives the start) |
| Engine init | `init engine (profile, create kv cache, warmup model) took ...` |
| Server ready | first successful `GET /health` |

## Keeping the endpoints private

1. Model Services are headless `ClusterIP` services. Only the router has a NodePort.
2. The router forwards three paths only. `/sleep` and `/wake_up` answer 404 (unit tested).
3. A NetworkPolicy lets only the operator, the router and Prometheus connect to model pods.
   A test pod was refused.
