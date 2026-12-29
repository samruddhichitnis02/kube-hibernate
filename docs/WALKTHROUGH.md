# Walkthrough

This document explains the whole project step by step. You do not need to know Kubernetes or Go before you start.
Read it next to the code: every section names the file it explains.

## 1. The problem in one picture

A GPU has little memory. A language model must be in GPU memory to answer. We have four models, and only about two fit.

* Keep a model loaded all the time: fast, but it blocks memory while nobody uses it.
* Stop it when idle: memory is free, but the next user waits about a minute.
* **Middle way:** move the model's weights to normal RAM. The program keeps running, so coming back takes less than a
  second.

That gives three states: **HOT** (on the GPU), **WARM** (asleep, weights in RAM), **COLD** (not running).

## 2. Words you need

| Word | Meaning |
|---|---|
| Pod | One running copy of a program in Kubernetes |
| Custom resource | A new kind of object that we add to Kubernetes. Ours is `ModelDeployment` |
| Operator | A program that watches such objects and makes reality match them |
| Reconcile | One round of "compare what is wanted with what exists, then fix the difference" |
| vLLM | The program that loads a model and answers requests |
| Sleep Mode | A vLLM feature: weights go to RAM, GPU memory becomes free |
| TTFT | Time to first token: how long a user waits until the answer begins |
| P50 / P99 | Half of all requests are faster than P50. 99 of 100 are faster than P99 |
| KV cache | GPU memory in which a model remembers the text of running requests |

## 3. The life of one request

1. A user sends a normal OpenAI-style request to the **router**, with a model name.
2. The router asks the **operator**: "I need this model." It waits on that call.
3. If the model is HOT, the operator answers at once with the address of the pod.
4. If the model is WARM, the operator calls vLLM's `/wake_up`. If it is COLD, it creates a pod and waits for it.
5. If the GPU is full, the operator first puts another model to sleep.
6. The router forwards the request and streams the answer back.
7. The router closes its call to the operator. That tells the operator the model is free again.

## 4. The code, in reading order

### `api/v1alpha1/modeldeployment_types.go`: what a user can configure
Plain Go structs. The comments that start with `+kubebuilder` are instructions for a generator. It writes the CRD file
in `deploy/crd/`, with limits and default values. Kubernetes then refuses wrong input by itself.

### `internal/policy/policy.go`: the brain
Start with `Decide` near the middle. It gets a list of models and the time, and returns a list of actions such as
"Sleep model A, because model B needs memory". It never touches a real pod.

* `world` is a scratch copy of the situation. It tracks memory that is free now (`freeGPU`) and memory that will be free
  soon (`soonGPU`).
* Each rule is one short method: `finishDrains`, `retireOutdated`, `serveDemand`, `rollOut`, `keepMinimum`, `scaleOut`,
  `idle`. The table in [DESIGN.md](DESIGN.md) explains them.
* `makeRoom` chooses victims. It first makes a plan on paper. If the plan does not free enough memory, it does nothing.

**Question you may get:** *How do you know the budget is never exceeded?* `TestBudgetIsNeverExceeded` plays 20,000 random
steps and checks the sum after every step.

### `internal/tier/manager.go`: the hands
The manager remembers every replica, every held request and every lease.

* `Run` is a loop. It wakes up when something changes, and at least four times per second. Each round calls `step`.
* `step` asks the policy what to do and starts each action in its own goroutine. A goroutine is a very light thread.
* `Acquire` puts a request into the queue of its model and waits. `grant` gives waiting requests a HOT replica.
* `Lease.Release` marks the replica as less busy. `sync.Once` makes a second call harmless.

**Locks.** `mu` protects all data and is only held for a very short time. `gpu` is a second lock, held during a sleep or
wake, so only one of them runs at a time. Slow work never happens while `mu` is held.

**Question:** *Can a model go to sleep while it answers?* No. The policy never sleeps a replica with `InFlight > 0`, and
every running request counts as in flight until its lease ends.

### `internal/leaseapi/leaseapi.go`: how router and operator talk
The operator answers `GET /internal/acquire` with one line of JSON and then keeps the connection open. When the router
closes it, `r.Context().Done()` fires and the lease is released. If the router crashes, the network closes the
connection, so nothing stays locked.

### `internal/router/router.go`: the front door
`proxy` reads the request, gets a lease, and calls `forward`. `forward` returns `done=false` if nothing was sent to the
user yet. Then `proxy` tries again on another replica and tells the operator which one failed.

### `internal/kube/`: real pods
`pod.go` builds the pod: image, command line, GPU, volumes, health checks. `Revision` hashes the settings that need a new
pod. Changing a timeout does not change the hash, so nothing restarts. `executor.go` creates pods, follows their log and
waits for the health check.

### `internal/coldstart/phases.go`: the stopwatch
Kubernetes can return logs with exact timestamps. The tracker looks for four known lines and calculates how long each
phase took. The phases always add up to the whole start.

### `internal/controller/modeldeployment.go`: the Kubernetes side
`Reconcile` runs when a `ModelDeployment`, its Service or one of its pods changes. It

1. tells the manager about new settings,
2. makes sure the Service exists,
3. reports dead pods to the manager and adopts pods it does not know (after an operator restart),
4. writes the current state to the object's status, which `kubectl get md` shows.

`PolicyReconciler` does the same for the ConfigMap with the policy settings.

### `cmd/`: the programs
`operator`, `router`, and `gpu-exporter`, a tiny program that publishes `nvidia-smi` readings for Prometheus.

## 5. What happens when something breaks

* **A pod dies.** The router's connection fails. If the user has not received anything yet, the router asks for another
  replica. The operator checks the pod's health, removes it and starts a new one. Held requests wait.
* **A pod can not start.** The operator waits 2, 4, 8 ... seconds between attempts, up to a minute.
* **The operator restarts.** It finds running pods, asks each one `/is_sleeping`, and continues. The router repeats its
  call until the operator is back.
* **The policy file has a typo.** The operator logs an error and keeps the old settings.

## 6. How the measurements work

`bench/workload.py` creates traffic from a seed, so every policy gets exactly the same requests. `bench/client.py` sends
them on schedule and notes when the first token arrives. `bench/run.py` saves requests, state changes and GPU memory of
every run. `bench/analyze.py` turns them into `results/summary.json`. The README is filled from that file, and
`verify_claims.py` checks it against the raw data.

## 7. Try it

```bash
kubectl -n kube-hibernate get md -w                 # watch the states change
curl http://127.0.0.1:30080/v1/chat/completions -H 'content-type: application/json' \
  -d '{"model":"qwen3-0.6b","messages":[{"role":"user","content":"Hello"}]}' -i
```

The headers `X-KH-Tier`, `X-KH-Queue-Ms` and `X-KH-Wake-Ms` show what the request had to wait for.

## 8. Questions to practise

1. Why is the operator limited to one replica? *It owns the one GPU budget. Two owners could both spend it.*
2. Why does a stopping pod still count? *Its memory is free only when the process is gone.*
3. Why not evict a busy model at once? *That would cut or delay running answers. It is drained first.*
4. Why does WARM still use some GPU memory? *The CUDA context of the process stays there.*
5. Why is a fast loader not enough? *Weight loading is only one part of a cold start. See the phase chart in the README.*
