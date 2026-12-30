# kube-hibernate

**Four AI models share one small GPU. Models that nobody uses go to sleep, and wake up when a request arrives.**

![Four models share one GPU](docs/gifs/cluster_replay.gif)

*A recorded run. Each card is one model. Red is on the GPU, yellow is asleep, blue is stopped. Black dots are requests
that wait. The bar below shows how full the GPU is.*

## Results at a glance

Four ways of sharing the GPU got exactly the same requests. This is the bursty traffic, mean of
3 runs.

| | Always-on | Scale-to-zero | Swap, no sleep | **HOT/WARM/COLD** |
|---|---:|---:|---:|---:|
| Requests answered | 85% | 100% | 100% | **100%** |
| Answer began within `2 s` (of all requests) | 85% | 22% | 35% | **68%** |
| Typical wait for the first word (P50) | 44 ms | 52.0 s | 39.1 s | **486 ms** |
| Longest waits (P99) | 236 ms | 148 s | 166 s | **123 s** |
| Mean GPU memory in use | 3.6 GiB | 1.8 GiB | 2.4 GiB | **2.5 GiB** |

The longest waits (P99) come from full model starts: on this laptop only 3 of the 4 models fit in RAM, so a request for
the 4th model sometimes has to wait for a full start.

| Other measurements | Result |
|---|---:|
| Waking a sleeping model (median of 80) | 267 ms |
| Starting a stopped model (mean of 12) | 49.8 s |
| Requests lost when a model's only pod was killed | 1 of 399 |
| Requests lost during a version update | 0 of 477 |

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

* **Sleeping models make most of the difference.** With HOT/WARM/COLD, 68% of all requests got their first word within
  `2 s`. Swap reached 35% with almost the same amount of GPU memory.
* **The typical wait changes from run to run.** Here it was 486 ms. Three more runs with the same settings, in
  experiment 6, gave 530 ms in the best and 17.5 s in the worst run.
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
| 🟡 **WARM** | Asleep in normal memory. The program keeps running | A little | 267 ms |
| 🔵 **COLD** | Only on disk. Nothing runs | None | 49.8 s |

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
| What if normal memory is full? | The least popular WARM model is stopped. If two are equally popular, the one that was unused for longest |

Every number can be changed: per model in [50-models.yaml](deploy/app/50-models.yaml), for the cluster in
[10-policy.yaml](deploy/app/10-policy.yaml). [DESIGN.md](docs/DESIGN.md) gives the reason for each rule.

## Test setup

| | |
|---|---|
| Computer | One NVIDIA GPU with 6 GB of memory, 16 GB RAM |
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

**Bursty traffic.** The typical wait was 486 ms with HOT/WARM/COLD, 39.1 s with swap and
52.0 s with scale-to-zero. The three HOT/WARM/COLD runs were close together, from 381 ms to
544 ms. The most popular model was never stopped to free normal memory in these three runs. In other runs it was, and
then its requests pile up until it has started again. Experiment 7 looks at this.

**Fast switching.** Here all four models are needed again and again, but only three fit in normal memory. HOT/WARM/COLD
gave 41% fast answers, swap 31% and scale-to-zero 10%. Always-on gave 51%, but it left all other requests
without an answer.

**The slowest requests** (P99) waited more than two minutes on average under all three policies that serve every model. HOT/WARM/COLD
was a little better, but sleep does not remove full starts. It only makes them rarer: 5.7 per bursty run, against 8.0
with swap and 8.7 with scale-to-zero.

**Full starts are slower with HOT/WARM/COLD.** The median was 60.3 s, against 45.8 s with scale-to-zero. The likely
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
| Requests answered | 85.0% (81.0% to 89.6%) | 100.0% | 100.0% | 100.0% |
| Failed or rejected requests | 53.7 (38.0 to 62.0) | 0.0 | 0.0 | 0.0 |
| First word within `2 s`, of all requests | 85.0% (81.0% to 89.6%) | 22.0% (20.5% to 24.6%) | 35.3% (30.8% to 40.4%) | 67.9% (62.9% to 74.2%) |
| First word, P50 | 44 ms (43 ms to 45 ms) | 52.0 s (47.4 s to 54.8 s) | 39.1 s (29.4 s to 46.0 s) | 486 ms (381 ms to 544 ms) |
| First word, P99 | 236 ms (112 ms to 343 ms) | 148 s (143 s to 152 s) | 166 s (163 s to 170 s) | 123 s (114 s to 130 s) |
| Full answer, P99 | 1.1 s (957 ms to 1.2 s) | 148 s (143 s to 152 s) | 167 s (164 s to 170 s) | 124 s (115 s to 131 s) |
| Wake-ups from WARM | 0.0 | 0.0 | 0.0 | 50.7 (30.0 to 74.0) |
| Starts from COLD | 0.0 | 8.7 (8.0 to 9.0) | 8.0 | 5.7 (5.0 to 6.0) |
| Wake-up time from WARM, median | – | – | – | 273 ms (268 ms to 279 ms) |
| Start time from COLD, median | – | 45.8 s (44.4 s to 48.1 s) | 50.6 s (48.5 s to 51.8 s) | 60.3 s (56.4 s to 62.7 s) |
| Answered requests per second | 1.02 (0.87 to 1.12) | 0.90 (0.77 to 1.05) | 0.81 (0.71 to 0.88) | 0.95 (0.84 to 1.01) |
| Mean GPU memory in use | 3.6 GiB | 1.8 GiB (1.6 GiB to 2.0 GiB) | 2.4 GiB | 2.5 GiB |
| GPU cost | 1,087 (1,087 to 1,088) | 536 (479 to 597) | 731 (727 to 734) | 753 (740 to 763) |

| Fast switching | Always-on | Scale-to-zero | Swap, no sleep | HOT/WARM/COLD |
|---|---|---|---|---|
| Requests answered | 50.9% (49.5% to 52.6%) | 100.0% | 100.0% | 100.0% |
| Failed or rejected requests | 50.3 (45.0 to 54.0) | 0.0 | 0.0 | 0.0 |
| First word within `2 s`, of all requests | 50.9% (49.5% to 52.6%) | 9.6% (5.3% to 13.3%) | 31.3% (28.0% to 35.2%) | 40.7% (38.3% to 43.8%) |
| First word, P50 | 47 ms (45 ms to 48 ms) | 67.8 s (57.6 s to 73.3 s) | 50.8 s (41.3 s to 61.8 s) | 20.0 s (14.8 s to 29.6 s) |
| First word, P99 | 341 ms (311 ms to 362 ms) | 158 s (154 s to 161 s) | 162 s (156 s to 167 s) | 147 s (143 s to 149 s) |
| Full answer, P99 | 782 ms (751 ms to 827 ms) | 158 s (155 s to 162 s) | 162 s (156 s to 168 s) | 147 s (143 s to 150 s) |
| Wake-ups from WARM | 0.0 | 0.0 | 0.0 | 11.7 (10.0 to 14.0) |
| Starts from COLD | 0.0 | 7.0 | 5.3 (5.0 to 6.0) | 4.0 |
| Wake-up time from WARM, median | – | – | – | 399 ms (357 ms to 448 ms) |
| Start time from COLD, median | – | 45.5 s (44.7 s to 46.0 s) | 52.6 s (52.1 s to 53.5 s) | 63.3 s (60.4 s to 65.6 s) |
| Answered requests per second | 0.29 (0.28 to 0.30) | 0.33 (0.31 to 0.35) | 0.34 (0.32 to 0.38) | 0.37 (0.33 to 0.38) |
| Mean GPU memory in use | 3.6 GiB | 1.5 GiB (1.2 GiB to 1.6 GiB) | 2.4 GiB (2.4 GiB to 2.5 GiB) | 2.4 GiB (2.3 GiB to 2.4 GiB) |
| GPU cost | 651 (648 to 652) | 261 (215 to 296) | 440 (424 to 450) | 426 (421 to 434) |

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
| Qwen2.5 0.5B | 223 ms | 530 ms | 264 ms |
| Qwen3 0.6B | 376 ms | 600 ms | 408 ms |
| Qwen2.5 Coder 0.5B | 257 ms | 396 ms | 302 ms |
| SmolLM2 360M | 274 ms | 358 ms | 326 ms |

All 80 wake-ups worked. The slowest one took 642 ms. The first word came 317 ms after the request (median).
Waking only copies the weights back from normal memory to the GPU. The program is already running, so nothing has to be
prepared again.

In this test only one model was alive. In the mixed traffic of experiment 1 the median was 273 ms (bursty) and
399 ms (fast switching).

## Experiment 3: why is a cold start slow?

A stopped model goes through several steps before it can answer. We measured each step, with two ways of reading the model
from disk: the default loader of vLLM, and the **Run:ai Model Streamer**, which reads many parts at the same time.

![Cold start step by step](docs/gifs/coldstart_race.gif)

*The steps of a cold start, one after the other.*

![Cold start phases](docs/charts/coldstart_phases.png)

*Mean of 12 starts per loader. Orange is the only step that a faster loader can shorten.*

![Weight loading per model](docs/charts/weight_loading.png)

*Only the loading step, per model. The files were removed from the memory cache first, so they came from the disk.*

* A cold start took 51.3 s (37.8 s to 64.7 s) with the default loader and 49.8 s (38.4 s to 55.5 s) with
  the Model Streamer.
* Loading the weights took 5.0 s and 4.3 s. The gain is small, and the runs overlap.
* Most of the time goes to starting the Python program (25.6 s) and to preparing the engine (18.1 s).
  A faster loader can not help there.

These models are small, so there is little to load. This is also why sleeping helps so much: a sleeping model skips all of
these steps.

## Experiment 4: a model crashes

The only pod of a busy model was killed while requests kept coming. A pod is one running copy of a program.

![Pod killed under traffic](docs/gifs/pod_kill.gif)

*Requests during the crash. They wait and are answered by the new pod.*

The test ran 3 times with 133 requests each. A new pod was ready 49.4 s (46.8 s to 50.8 s) after the crash. At most
1 request per run failed. The animation shows the run with the failure.

A request fails only if its answer had already begun when the pod died. The user has a part of the answer by then, so the
router can not simply start over. All other requests wait, for 53.4 s at most, and then get their answer.

## Experiment 5: a new version, without a break

The model version was changed while requests kept coming.

![Rolling update under traffic](docs/gifs/rolling_update.gif)

*The new pod starts first. The old one stops after its last answer.*

The test ran 3 times with 159 requests each. **0 requests failed.** The longest wait for a first word was 433 ms.

This works because the GPU had room for the old and the new pod at the same time. If there is no room, the old pod stops
first, and the router holds the requests until the new one is ready.

## Experiment 6: how long should a model stay on the GPU?

If a model stays HOT longer, answers are faster, but it holds GPU memory longer. We tried different idle times.

![Latency against GPU memory](docs/charts/tradeoff.png)

*Lower left is best: short waits and little GPU memory. The labels show the idle time.*

![Idle timeout sweep](docs/charts/idle_sweep.png)

*The same runs, shown for each idle time.*

* **No idle time is clearly best for HOT/WARM/COLD.** The share of fast answers was between 50% with `120 s` and
  64% with `45 s`. Runs with the same setting differ by more than that, as the thin lines show.
* **A short time saves some GPU memory.** With `3 s` the mean use was 2.3 GiB, with `120 s` 2.5 GiB.
* **For scale-to-zero the choice matters more.** Its GPU memory grew from 1.8 GiB at `15 s` to 2.4 GiB at
  `120 s`, but its share of fast answers only rose from 26% to 30%.
* With `120 s`, scale-to-zero behaves almost like swap: every model that was stopped was pushed out by another one before
  its idle time was over.
* With `15 s`, one scale-to-zero run left 12 requests without an answer. They had waited for the full `180 s` that the
  router allows. All other runs of this experiment answered every request.

All points of this test were measured in one session. Experiment 1 also used `15 s`, but in another session, and
HOT/WARM/COLD gave more fast answers there: 68% against 55%. This shows how much results can differ between sessions.

## Experiment 7: which sleeping model should be stopped?

When normal memory is full, one sleeping model must be stopped. The first version stopped the model that was unused for
longest. The current version stops the least popular one. We measured HOT/WARM/COLD with both rules.

| | Fast answers, old rule | Fast answers, new rule | Typical wait, old rule | Typical wait, new rule | Stops with a choice, new rule |
|---|---:|---:|---:|---:|---:|
| Experiment 1, bursty | 60% | 68% | 9.6 s | 486 ms | 1 of 16 |
| Experiment 1, fast switching | 47% | 41% | 15.9 s | 20.0 s | 3 of 10 |
| Experiment 6, `3 s` | 67% | 52% | 361 ms | 8.3 s | 4 of 13 |
| Experiment 6, `15 s` | 68% | 55% | 313 ms | 6.3 s | 2 of 14 |
| Experiment 6, `45 s` | 68% | 64% | 318 ms | 1.1 s | 1 of 14 |
| Experiment 6, `120 s` | 67% | 50% | 328 ms | 5.5 s | 0 of 15 |
| **All bursty runs** | 66% | 58% | 2.2 s | 4.3 s | 8 of 72 |

*Mean of the runs. A fast answer begins within `2 s`. The last column shows how often the rule could choose between
several sleeping models.*

* **The new rule did not make answers faster overall.** Experiment 1 improved with bursty traffic. Fast switching and all
  four settings of experiment 6 got worse.
* **The rule almost never has a choice.** In 72 stops with bursty traffic, only 8 had more than one sleeping model to choose from.
  In all other cases both rules stop the same model.
* **So most of the difference is not caused by the rule.** With `120 s` there was never a choice, under either rule, and
  the share of fast answers still changed from 67% to 50%. The two rules were measured in different sessions, and full
  starts were slower in the second one: 61.4 s before and 65.8 s after.
* **When there is a choice, the new rule does what it should.** The old rule stopped the most popular model 3 times
  although another one was available. The new rule did this 0 times. But the most popular model was still stopped 8 times
  because it was the only one asleep.

More normal memory would help more than a better rule: with room for all four models, none would have to be stopped.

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
