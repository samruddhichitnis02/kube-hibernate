# kube-hibernate

**Four AI models share one small GPU. Models that nobody uses go to sleep, and wake up when a request arrives.**

![Four models share one GPU](docs/gifs/cluster_replay.gif)

*A recorded run. Each card is one model. Red is on the GPU, yellow is asleep, blue is stopped. Black dots are requests
that wait. The bar below shows how full the GPU is.*

## Results at a glance

Four ways of sharing the GPU got exactly the same requests. This is the bursty traffic, mean of
{{policies/tiered/bursty/n|int}} runs.

| | Always-on | Scale-to-zero | Swap, no sleep | **HOT/WARM/COLD** |
|---|---:|---:|---:|---:|
| Requests answered | {{policies/always-on/bursty/ok_pct/mean|pct}} | {{policies/scale-to-zero/bursty/ok_pct/mean|pct}} | {{policies/swap/bursty/ok_pct/mean|pct}} | **{{policies/tiered/bursty/ok_pct/mean|pct}}** |
| Answer began within `2 s` (of all requests) | {{policies/always-on/bursty/fast_pct/mean|pct}} | {{policies/scale-to-zero/bursty/fast_pct/mean|pct}} | {{policies/swap/bursty/fast_pct/mean|pct}} | **{{policies/tiered/bursty/fast_pct/mean|pct}}** |
| Typical wait for the first word (P50) | {{policies/always-on/bursty/ttft_p50/mean|secs}} | {{policies/scale-to-zero/bursty/ttft_p50/mean|secs}} | {{policies/swap/bursty/ttft_p50/mean|secs}} | **{{policies/tiered/bursty/ttft_p50/mean|secs}}** |
| Longest waits (P99) | {{policies/always-on/bursty/ttft_p99/mean|secs}} | {{policies/scale-to-zero/bursty/ttft_p99/mean|secs}} | {{policies/swap/bursty/ttft_p99/mean|secs}} | **{{policies/tiered/bursty/ttft_p99/mean|secs}}** |
| Mean GPU memory in use | {{policies/always-on/bursty/gpu_mean_mib/mean|gib}} | {{policies/scale-to-zero/bursty/gpu_mean_mib/mean|gib}} | {{policies/swap/bursty/gpu_mean_mib/mean|gib}} | **{{policies/tiered/bursty/gpu_mean_mib/mean|gib}}** |

| Other measurements | Result |
|---|---:|
| Waking a sleeping model (median of {{wake/all/n|int}}) | {{wake/all/wake_p50|secs}} |
| Starting a stopped model (mean of {{coldstart/runai_streamer/n|int}}) | {{coldstart/runai_streamer/total/mean|secs}} |
| Requests lost when a model's only pod was killed | {{podkill/failed_total|int}} of {{podkill/requests_total|int}} |
| Requests lost during a version update | {{rollout/failed_total|int}} of {{rollout/requests_total|int}} |

**Words used on this page**

| Word | Meaning |
|---|---|
| Request | One question that a user sends to a model |
| First word | The moment the answer begins to appear. Charts call this TTFT, "time to first token" |
| Typical wait (P50, median) | Half of all waits were shorter than this, half were longer |
| Longest waits (P99) | 99 of 100 waits were shorter than this. It shows the bad cases |
| ms | A thousandth of a second |
| GiB | A unit of memory, slightly more than a gigabyte |

**What the numbers say**

* **Sleeping models make most of the difference.** With HOT/WARM/COLD, {{policies/tiered/bursty/fast_pct/mean|pct}} of all requests got their first word within
  `2 s`. Swap reached {{policies/swap/bursty/fast_pct/mean|pct}} with almost the same amount of GPU memory.
* **Waking up takes less than a second.** A full start takes most of a minute.
* **The longest waits stay long.** Only three of the four models fit in normal memory. A request for the fourth one can
  still wait for a full start, and sometimes it first has to wait for another model's start.
* **Always-on is fastest for the models it keeps**, but it rejects every request for the other two.

## The problem

A GPU is a fast and expensive chip. An AI model must sit in the memory of the GPU before it can answer.

GPU memory is small. Our GPU has room for two of our four models. Most models are not busy all the time. If a model
stays on the GPU while nobody uses it, it blocks space that another model needs.

You can stop a model when it is idle. But starting it again is slow. The user has to wait for all of it.

## The idea: three states

| State | Where is the model? | Uses GPU memory? | Time until it can answer |
|---|---|---|---|
| 🔴 **HOT** | On the GPU | Yes, its full share | None |
| 🟡 **WARM** | Asleep in normal memory. The program keeps running | A little | {{wake/all/wake_p50|secs}} |
| 🔵 **COLD** | Only on disk. Nothing runs | None | {{coldstart/runai_streamer/total/mean|secs}} |

```mermaid
stateDiagram-v2
    direction LR
    COLD --> HOT: request arrives, start the model
    HOT --> WARM: idle, or another model needs the GPU
    WARM --> HOT: request arrives, wake up
    WARM --> COLD: unused for longer, or RAM is needed
    classDef hot fill:#e34948,color:#fff,stroke:#e34948
    classDef warm fill:#eda100,color:#191919,stroke:#eda100
    classDef cold fill:#2a78d6,color:#fff,stroke:#2a78d6
    class HOT hot
    class WARM warm
    class COLD cold
```

*How a model moves between the three states.*

The WARM state uses **Sleep Mode**, a feature of vLLM. vLLM is the program that runs the models.

## How it works

```mermaid
flowchart LR
    U([User]) -->|question| R[Router]
    R -->|I need model X| O[Operator]
    O -->|asks what to do| P[[Tiering policy]]
    O -->|start, sleep, wake, stop| V
    R -->|question| V
    V -->|answer| R
    subgraph V [One GPU]
        A[Model 1]
        B[Model 2]
        C[Model 3]
        D[Model 4]
    end
    O -.-> M[(Prometheus)]
    R -.-> M
    M -.-> G[Grafana dashboard]
    K[(ModelDeployment<br/>settings per model)] --> O
```

*All parts run inside one small Kubernetes cluster. Kubernetes is a system that starts and watches programs.*

**The router** is the front door. It takes requests in the common OpenAI format. If the model is not ready, the router
holds the request and does not reject it.

**The operator** is the manager. It starts models, puts them to sleep, wakes them up and stops them. It is the only part
that decides who gets GPU memory. It is written in Go.

**The policy** is the rule book. It is one small file. It only decides and never touches a model itself, so every rule can be
tested alone.

### A request's journey

![A request wakes a sleeping model](docs/gifs/request_journey.gif)

*One real request for a sleeping model, in slow motion. The times on the screen were measured.*

### The rules

| Question | Rule |
|---|---|
| When does a HOT model go to sleep? | After 15 seconds without a request |
| When does a WARM model stop? | After 120 seconds without a request |
| Are popular models treated differently? | Yes. From 20 requests per minute they stay HOT twice as long |
| What if the GPU is full? | Another model goes to sleep. Idle models go first, then low priority, then less popular, then longest unused |
| Can a model be put to sleep while it is answering? | No. It finishes its answers first |
| Who is served first? | The request that has waited longest |
| What if normal memory is full? | The WARM model that was unused for longest is stopped |

Every number can be changed: per model in [50-models.yaml](deploy/app/50-models.yaml), for the cluster in
[10-policy.yaml](deploy/app/10-policy.yaml). [DESIGN.md](docs/DESIGN.md) gives the reason for each rule.

## Test setup

| | |
|---|---|
| Computer | Laptop, NVIDIA RTX 3060 Laptop GPU with 6 GB, 16 GB RAM |
| System | Windows 11, WSL2 (10 GB RAM, 4 CPU cores), Ubuntu 24.04 |
| Software | k3s 1.37.4, vLLM 0.36.0, NVIDIA device plugin 0.20.2, Go 1.27.5, Prometheus 3.17.0, Grafana 13.4.1 |
| Models | Qwen2.5 0.5B, Qwen3 0.6B, Qwen2.5 Coder 0.5B, SmolLM2 360M (all "Instruct" or chat models) |
| Limits | 2 models HOT at once (GPU memory), 3 models HOT or WARM at once (normal memory) |

**Two kinds of traffic.** Both come from a fixed random seed, so every policy gets exactly the same requests.

* **Bursty** (300 seconds): two models are popular, two are used rarely. Requests come in groups with quiet times between.
* **Fast switching** (180 seconds): every few seconds the traffic jumps to another model. This is the hardest case.

**Four policies.**

| Policy | What it does |
|---|---|
| Always-on | The two most popular models stay HOT forever. Requests for the other two are rejected |
| Scale-to-zero | Idle models are stopped. The next request starts them again |
| Swap, no sleep | A model is stopped only when another one needs its place |
| HOT/WARM/COLD | This project |

Every policy ran 3 times per traffic type. Charts show the mean, and a thin black line from the lowest to the highest run.

## Experiment 1: four policies, same traffic

![Race of the four policies](docs/gifs/policy_race.gif)

*Each dot is one real request. Higher means a longer wait. A pink cross is a request without an answer.*

![Share of requests answered within a time](docs/charts/ttft_cdf.png)

*How many requests had their first word after a given time. Further left and higher is better. A line that stops below
the top means that some requests never got an answer.*

**Bursty traffic.** The typical wait was {{policies/tiered/bursty/ttft_p50/mean|secs}} with HOT/WARM/COLD, {{policies/swap/bursty/ttft_p50/mean|secs}} with swap and
{{policies/scale-to-zero/bursty/ttft_p50/mean|secs}} with scale-to-zero. The three HOT/WARM/COLD runs were very different: {{policies/tiered/bursty/ttft_p50/min|secs}} in the best and
{{policies/tiered/bursty/ttft_p50/max|secs}} in the worst run. In the worst run, the most popular model was stopped early to free normal memory, and its
requests piled up until it had started again. The rule for normal memory only looks at how long a model was unused. It
does not look at how popular the model is.

**Fast switching.** Here all four models are needed again and again, but only three fit in normal memory. HOT/WARM/COLD
gave {{policies/tiered/switching/fast_pct/mean|pct}} fast answers, swap {{policies/swap/switching/fast_pct/mean|pct}} and scale-to-zero {{policies/scale-to-zero/switching/fast_pct/mean|pct}}. Always-on gave {{policies/always-on/switching/fast_pct/mean|pct}}, but it left all other requests
without an answer.

**The slowest requests** (P99) waited more than two minutes on average under all three policies that serve every model. HOT/WARM/COLD
was a little better, but sleep does not remove full starts. It only makes them rarer: {{policies/tiered/bursty/wakes_cold/mean|f1}} per bursty run, against {{policies/swap/bursty/wakes_cold/mean|f1}}
with swap and {{policies/scale-to-zero/bursty/wakes_cold/mean|f1}} with scale-to-zero.

**Full starts are slower with HOT/WARM/COLD.** The median was {{policies/tiered/bursty/wake_cold_p50/mean|secs}}, against {{policies/scale-to-zero/bursty/wake_cold_p50/mean|secs}} with scale-to-zero. The likely
reason is that sleeping models stay in memory and more programs share the same processor and RAM.

**GPU memory.** Scale-to-zero used the least GPU memory. It pays for that with the longest typical waits.

![Latency of the four policies](docs/charts/latency_bars.png)

*Typical wait (P50) and longest waits (P99). TTFT is the time until the first word. End-to-end is the time until the full
answer. Always-on only counts the two models that it serves.*

![Fast answers, failures and throughput](docs/charts/throughput_failed.png)

*Share of fast answers, share of failed requests, and answered requests per second.*

### All numbers

Mean of the runs. Lowest and highest run in brackets.

| Bursty traffic | Always-on | Scale-to-zero | Swap, no sleep | HOT/WARM/COLD |
|---|---|---|---|---|
@@TABLE bursty@@

| Fast switching | Always-on | Scale-to-zero | Swap, no sleep | HOT/WARM/COLD |
|---|---|---|---|---|
@@TABLE switching@@

*GPU cost is GPU memory multiplied by time, in GiB-seconds.*

### What the models did

![State of each model over time](docs/charts/state_timeline.png)

*One bursty run per policy. Colours show the state of each model. Small ticks are requests.*

![GPU memory over time](docs/charts/gpu_over_time.png)

*GPU memory in the same runs, measured twice per second.*

![Wake-ups per model](docs/charts/wakeups_per_model.png)

*How often each model had to be woken (yellow) or started (blue) in one run.*

## Experiment 2: how fast does a model wake up?

![Wake-up time by tier](docs/charts/wake_latency.png)

*Each dot is one wake-up. Every labelled step to the right means ten times longer.*

| Model | Wake-up, median | Wake-up, P99 | First word after waking, median |
|---|---:|---:|---:|
| Qwen2.5 0.5B | {{wake/qwen2.5-0.5b/wake_p50|secs}} | {{wake/qwen2.5-0.5b/wake_p99|secs}} | {{wake/qwen2.5-0.5b/ttft_p50|secs}} |
| Qwen3 0.6B | {{wake/qwen3-0.6b/wake_p50|secs}} | {{wake/qwen3-0.6b/wake_p99|secs}} | {{wake/qwen3-0.6b/ttft_p50|secs}} |
| Qwen2.5 Coder 0.5B | {{wake/qwen2.5-coder-0.5b/wake_p50|secs}} | {{wake/qwen2.5-coder-0.5b/wake_p99|secs}} | {{wake/qwen2.5-coder-0.5b/ttft_p50|secs}} |
| SmolLM2 360M | {{wake/smollm2-360m/wake_p50|secs}} | {{wake/smollm2-360m/wake_p99|secs}} | {{wake/smollm2-360m/ttft_p50|secs}} |

All {{wake/all/n|int}} wake-ups worked. The slowest one took {{wake/all/wake_max|secs}}. The first word came {{wake/all/ttft_p50|secs}} after the request (median).
Waking only copies the weights back from normal memory to the GPU. The program is already running, so nothing has to be
prepared again.

In this test only one model was alive. In the mixed traffic of experiment 1 the median was {{policies/tiered/bursty/wake_warm_p50/mean|secs}} (bursty) and
{{policies/tiered/switching/wake_warm_p50/mean|secs}} (fast switching).

## Experiment 3: why is a cold start slow?

A stopped model goes through several steps before it can answer. We measured each step, with two ways of reading the model
from disk: the default loader of vLLM, and the **Run:ai Model Streamer**, which reads many parts at the same time.

![Cold start step by step](docs/gifs/coldstart_race.gif)

*The steps of a cold start, one after the other.*

![Cold start phases](docs/charts/coldstart_phases.png)

*Mean of {{coldstart/auto/n|int}} starts per loader. Orange is the only step that a faster loader can shorten.*

![Weight loading per model](docs/charts/weight_loading.png)

*Only the loading step, per model. The files were removed from the memory cache first, so they came from the disk.*

* A cold start took {{coldstart/auto/total|secs|range}} with the default loader and {{coldstart/runai_streamer/total|secs|range}} with
  the Model Streamer.
* Loading the weights took {{coldstart/auto/phases/weight_loading/mean|secs}} and {{coldstart/runai_streamer/phases/weight_loading/mean|secs}}. The gain is small, and the runs overlap.
* Most of the time goes to starting the Python program ({{coldstart/auto/phases/process_init/mean|secs}}) and to preparing the engine ({{coldstart/auto/phases/engine_init/mean|secs}}).
  A faster loader can not help there.

These models are small, so there is little to load. This is also why sleeping helps so much: a sleeping model skips all of
these steps.

## Experiment 4: a model crashes

The only pod of a busy model was killed while requests kept coming. A pod is one running copy of a program.

![Pod killed under traffic](docs/gifs/pod_kill.gif)

*Requests during the crash. They wait and are answered by the new pod.*

The test ran {{podkill/n|int}} times with {{podkill/requests/mean|int}} requests each. A new pod was ready {{podkill/recovery_s|secs|range}} after the crash. At most
{{podkill/failed/max|int}} request per run failed. The animation shows the run with the failure.

A request fails only if its answer had already begun when the pod died. The user has a part of the answer by then, so the
router can not simply start over. All other requests wait, for {{podkill/ttft_max/max|secs}} at most, and then get their answer.

## Experiment 5: a new version, without a break

The model version was changed while requests kept coming.

![Rolling update under traffic](docs/gifs/rolling_update.gif)

*The new pod starts first. The old one stops after its last answer.*

The test ran {{rollout/n|int}} times with {{rollout/requests/mean|int}} requests each. **{{rollout/failed/max|int}} requests failed.** The longest wait for a first word was {{rollout/ttft_max/max|secs}}.

This works because the GPU had room for the old and the new pod at the same time. If there is no room, the old pod stops
first, and the router holds the requests until the new one is ready.

## Experiment 6: how long should a model stay on the GPU?

If a model stays HOT longer, answers are faster, but it holds GPU memory longer. We tried different idle times.

![Latency against GPU memory](docs/charts/tradeoff.png)

*Lower left is best: short waits and little GPU memory. The labels show the idle time.*

![Idle timeout sweep](docs/charts/idle_sweep.png)

*The same runs, shown for each idle time.*

* **HOT/WARM/COLD hardly depends on this setting.** Between `3 s` and `120 s`, the share of fast answers stayed between
  {{sweep/tiered-120s/fast_pct/mean|pct}} and {{sweep/tiered-45s/fast_pct/mean|pct}}. A wrong guess costs little, because waking up is so quick.
* **A short time saves some GPU memory.** With `3 s` the mean use was {{sweep/tiered-3s/gpu_mean_mib/mean|gib}}, with `120 s` {{sweep/tiered-120s/gpu_mean_mib/mean|gib}}.
* **For scale-to-zero the choice matters more.** Its GPU memory grew from {{sweep/scale-to-zero-15s/gpu_mean_mib/mean|gib}} at `15 s` to {{sweep/scale-to-zero-120s/gpu_mean_mib/mean|gib}} at
  `120 s`, but its share of fast answers only rose from {{sweep/scale-to-zero-15s/fast_pct/mean|pct}} to {{sweep/scale-to-zero-120s/fast_pct/mean|pct}}.
* With `120 s`, scale-to-zero behaves almost like swap: every model that was stopped was pushed out by another one before
  its idle time was over.

All points of this test were measured in one session. It is a different session from experiment 1, so the numbers for
`15 s` differ a little.

## Live dashboard

![Grafana dashboard during a run](docs/gifs/grafana.gif)

*The Grafana dashboard, recorded during a real run.*

![Grafana dashboard](docs/screenshots/grafana.png)

*The full dashboard. It shows model states, GPU memory, wake-ups, waiting requests and latency.*

## How to run it

You need Windows 11 with WSL2, an NVIDIA GPU with 6 GB, and about 60 GB of free disk space.

```bash
bash scripts/all.sh     # creates the cluster, runs every experiment, draws every chart, writes this page
```

The full run takes about 6 hours. Finished steps are skipped, so it can be stopped and started again.
Inside the cluster machine, `make all` does the same. `make test` runs the tests and needs no GPU.

Every number on this page comes from the files in [results/](results/). `make verify` calculates them again from the raw
data and compares them with this page.

## Where to find things

| Folder | Content |
|---|---|
| [internal/policy](internal/policy) | The rules |
| [internal/tier](internal/tier) | Carries out the rules, keeps track of requests |
| [internal/router](internal/router) | The front door |
| [internal/controller](internal/controller), [internal/kube](internal/kube) | Connection to Kubernetes |
| [deploy](deploy) | Everything that is installed in the cluster |
| [bench](bench) | Traffic, experiments, charts, animations |
| [docs/WALKTHROUGH.md](docs/WALKTHROUGH.md) | The code explained step by step |
| [docs/DESIGN.md](docs/DESIGN.md) | Every decision and its alternatives |
| [LOG.md](LOG.md) | Problems and how they were fixed |
