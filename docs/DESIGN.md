# Design decisions

Each entry says what was chosen, what else was possible, and why.

## Cluster

### k3s in its own WSL2 distribution
* **Alternatives:** kind or minikube on Docker Desktop; k3s in the existing Ubuntu.
* **Why:** k3s is one binary and finds the NVIDIA container runtime by itself. The device plugin detects WSL2. A
  separate distribution keeps the rest of the machine unchanged and makes the setup repeatable.

### GPU time-slicing with 8 shares
* **Alternatives:** MPS; one pod with all models.
* **Why:** a pod must request `nvidia.com/gpu` to get the GPU, and there is only one. Time-slicing advertises it eight
  times. The shares have **no memory limit**, so Kubernetes can not protect GPU memory. The operator's budget does that.

### Compressed swap in RAM (zram)
* **Alternatives:** more RAM for WSL2; a swap file on the SSD.
* **Why:** a sleeping model leaves a lot of idle Python memory behind. zram compresses it without wearing the SSD.
  The kubelet setting `LimitedSwap` lets pods use it.

## Architecture

### The operator decides, the router only forwards
* **Alternatives:** the router makes decisions; both share state in Redis or in custom resources.
* **Why:** GPU memory is one shared budget, so one process must own it. The operator therefore runs as a single
  replica with the `Recreate` strategy.

### Leases over an open HTTP connection
* **Alternatives:** the router reports counters every second; writing annotations to the Kubernetes API per request.
* **Why:** the operator must know which models are busy *at this moment*, or it could put a model to sleep under a
  running request. The router opens one request to the operator per user request. The operator answers when the model
  is HOT, and the lease ends when the connection closes. If the router crashes, all its leases end by themselves.
* **Cost:** one extra call inside the cluster per request.

### The manager starts pods directly, not through Deployments
* **Alternatives:** one Deployment per model, scaled between 0 and 1.
* **Why:** the operator must choose *which* pod sleeps, wakes or stops, and it must measure every phase of a start.
  A Deployment hides both. Pods still have an owner reference, so Kubernetes removes them with their ModelDeployment.

### The policy is a pure function
* `policy.Decide(config, models, now)` returns a list of moves. It does no I/O and has no memory.
* **Why:** every rule can be tested with a small table, and a randomised test can run 20,000 steps in milliseconds.

## Tiering rules

| Rule | What it does | Why |
|---|---|---|
| R1 drained | A draining model whose last request finished moves down | Running requests are never cut |
| R2 outdated | A WARM replica of an old version is stopped | It would never serve again |
| R3 demand | A model with held requests is activated, longest wait first. If memory is short, victims are chosen | Fair order; nobody waits forever |
| R4 rollout | Start the new version, then drain the old one. Without room, drain first and hold requests | No dropped requests in either case |
| R5 minimum | Keep `minReplicas` alive; in always-on mode keep the pinned models HOT | Lets an owner rule out cold starts |
| R6 scale-out | Add a replica if all are full and memory is free | Never evicts another model for an extra copy |
| R7 hot idle | HOT and idle for `hotIdleTimeout`: go WARM | Frees GPU memory |
| R8 warm idle | WARM and unused for `warmIdleTimeout`: go COLD | Frees CPU RAM |

**Who is evicted first?** Idle before busy, then low priority, then low request rate, then longest unused. A busy model
is protected for `minHot` after it became HOT, so two busy models do not throw each other out all the time.

**Popular models** (at least `popularRate` requests per minute) stay HOT `popularFactor` times longer.

**Two budgets.** GPU memory limits HOT models. CPU RAM limits HOT plus WARM models. If RAM is short, the WARM model with the
lowest request rate is stopped first. If two rates are equal, the one that was unused for longest goes first.

### Memory is counted before it is used
A starting or waking model counts with its full HOT memory from the first moment, and a stopping model counts until its
pod is gone. The real use is always at or below the number in the books.
* **Cost:** a cold start holds its GPU share while Python is still starting. Starting first and evicting later would use
  the GPU better, but it could run out of memory halfway.

### One sleep or wake at a time, one cold start at a time
* vLLM checks that GPU memory did not grow while it goes to sleep. A second model that takes memory at that moment could
  break this check.
* Cold starts mostly need CPU. Two at once on four cores would slow both down.
* Making room for a cold start also reserves the start slot. Otherwise a second model would push someone out and then
  wait for its turn, while that place on the GPU stays empty.

### If RAM is short, the least popular WARM model is stopped
* The request rate of the last 60 seconds (`rateWindow`) decides. "Unused for longest" only breaks ties. Models with
  waiting requests and models protected by `minReplicas` are never chosen.
* **Alternative, used in the first version:** always stop the model that was unused for longest. A popular model could
  then be stopped during a short pause, and needed a full cold start right after it.
* **Effect:** no measurable gain overall. Experiment 1 with bursty traffic rose from 60% to 68% fast answers, but fast
  switching fell from 47% to 41%, and the idle-time test fell at all four settings. Over all 15 bursty runs the share was
  66% before and 58% after.
* **Why so little changes:** three models fit in RAM and up to two of them are HOT, so usually only one is WARM. Only 8 of
  72 stops had more than one candidate. With one candidate both rules do the same. At the 120 s setting there was never a
  choice, and the result still moved from 67% to 50%, so differences of this size come from the session and not
  from the rule.
* **Why the rule stays:** with a choice, it never stopped the most popular model (the old rule did 3 times). It costs
  nothing, and it matters more on a machine where more models fit in RAM.
* **Not tried:** also considering idle HOT models when the only WARM model is popular, or keeping one popular model
  always alive with `minReplicas`. The first would add choices, but it takes a model off the GPU.
* The numbers come from `ram_rule` in `results/summary.json`. The runs with the old rule are in `results/runs_old_rule`.

## Router

### Nothing is sent to the client before the first bytes of the answer
* **Why:** until then the request can be repeated on another replica. After that it can not, because the client already
  has part of an answer. A stream that breaks later is closed hard, so the client sees an error and not a short answer.

### Only three paths are forwarded
`/v1/chat/completions`, `/v1/completions` and `/v1/models`. vLLM serves `/sleep` on the same port as inference, so a proxy
that forwards everything would expose it.

## vLLM settings

* **Rust API server (`vllm-rs`)**: saves the RAM of a second Python process.
* **`--sleep-mode-offload-cudagraph`**: also frees CUDA graph buffers while asleep.
* **Shared compile caches** (`VLLM_CACHE_ROOT`, `TRITON_CACHE_DIR`) on the node: only the very first start compiles.
* **Sleep level 1**, not 2: level 2 drops the weights and must load them from disk again.

## Experiments

* **Open-loop traffic.** Requests leave on schedule even if earlier ones still wait. A slow policy can not slow down its
  own traffic and look better than it is.
* **Fixed answer length** (`ignore_eos`), so every policy does the same work.
* **Steady state.** Each policy first gets one request per model. The very first boot is measured separately, in the
  cold-start test.
* **Same loader for all policies** (Model Streamer), so only the policy differs.
* **Failed requests stay in the picture.** Latency percentiles only cover answered requests. Therefore every table also
  shows failures and the share of *all* requests that got a first token quickly.
* **Swap** keeps as many models loaded as fit, like the other policies. A version with a single model slot would look
  worse only because it uses less memory.
* **Cost proxy:** GPU memory measured with `nvidia-smi`, summed over the traffic window.
