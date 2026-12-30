# LOG

What went wrong while building this project, and how it was fixed. Newest entries are at the bottom.

## 1. No root access in the existing Ubuntu
* **Problem.** k3s and the NVIDIA toolkit need root, and `sudo` asked for a password.
* **Fix.** The project has its own WSL2 distribution, `kube-hibernate` (Ubuntu 24.04). The existing one was not
  changed. `wsl --unregister kube-hibernate` removes everything.

## 2. The laptop goes to sleep after 3 minutes
* **Problem.** Windows suspends WSL2 when the laptop sleeps. That would ruin long runs.
* **Fix.** `scripts/keep_awake.ps1` asks Windows to stay awake and changes no setting. Each run also compares two
  clocks; if the machine was suspended for more than 2 s, the run is repeated.

## 3. Policy bugs found by a randomised test
`TestBudgetIsNeverExceeded` plays 20,000 random steps against the policy. It found two bugs:
* Stopping a WARM model was counted as if it still held its full HOT memory.
* A model that was being drained while requests waited for it got a second, cold copy. Now those requests wait for the
  replica to finish and be woken again.

A third bug was found by reading the code: memory promised to a waiting model could be taken by a smaller one.

## 4. First sleep and wake measurements were wrong
* **Problem.** The first numbers were 0.2 ms. The server was not up yet, and every call was refused.
* **Fix.** The numbers were thrown away. Scripts now stop if the health check fails.

## 5. Compiled GPU kernels were rebuilt at every start (35 s)
* **Problem.** Triton keeps its cache in the home directory, which is lost with the pod.
* **Fix.** `TRITON_CACHE_DIR` points to a volume on the node. The step went from 34 s to 0.1 s.

## 6. vLLM 0.36 has no "loading starts" log line
* **Fix.** The end line contains the duration, so the start is calculated from it.

## 7. CPU RAM is the second limit
* **Problem.** One model needed about 3.3 GB of RAM when HOT and 4.3 GB after its first sleep. WSL2 has 10 GB. With a
  third model starting, WSL2 stopped answering for a while.
* **Tried.** `fork` instead of `spawn`: vLLM forces `spawn` on WSL2. Turning off `torch.compile`: no RAM saved, and
  slower answers.
* **Fix.** The Rust API server (`vllm-rs`) saves about 430 MB per model. Compressed swap in RAM (zram) shrinks idle
  Python memory about 2.6 times (5,052 MiB stored in 1,961 MiB) without writing to the SSD. One model now costs about
  2.6 GB, so three can be alive at once. The policy has a RAM budget next to the GPU budget.

## 8. Pods could not use swap
* **Problem.** The kubelet sets the swap limit of containers to 0.
* **Fix.** kubelet `swapBehavior: LimitedSwap`, and a memory request on every model pod.

## 9. A Go client created models with a timeout of 0 s
* **Problem.** `omitempty` does nothing for a Go struct, so unset durations were sent as `0s` and the CRD default was
  skipped. The controller test with a real API server found it.
* **Fix.** `omitzero`.

## 10. ko wanted Docker
* **Problem.** The repository name `ko.local` makes ko load images into Docker, which is not installed.
* **Fix.** Another local name and `--tarball`; k3s imports the file.

## 11. The laptop went into standby although it was asked to stay awake
* **Problem.** Laptops with Modern Standby enter a low-power state when the screen turns off, even if a program asks for
  the system to stay on. The Windows event log showed it during a trial run.
* **Fix.** `scripts/keep_awake.ps1` now also keeps the screen on. All trial results were thrown away.

## 12. The clock inside WSL2 jumped by several seconds
* **Problem.** The check for a suspended machine kept repeating runs. The machine was not suspended. The clock of WSL2
  ran 1.3% too fast and was then set back in steps.
* **Fix.** `kh-clock.service` selects the Hyper-V clock source, and `systemd-timesyncd` is off, because Windows already
  sets the time. After that both clocks agreed within 2 ms over 40 s. No published number was measured before this fix.

## 13. Stopping a pod took 5 seconds longer than needed
* **Problem.** The pod's grace period was 5 s, and its memory counts until the process is gone.
* **Fix.** The operator only stops drained pods, so 1 s is enough.

## 14. Compressed swap was almost full
* **Problem.** 7 of 8 GB were in use with three models alive.
* **Fix.** The zram device now has 12 GB. It only takes real RAM for what is stored in it, after compression.

## 15. Models were evicted too early, which made two policies look worse
* **Problem.** Only one cold start runs at a time. While room was made for the first waiting model, the start slot was
  not reserved. So a second waiting model also evicted someone, and then waited about 50 s for its turn. That place on
  the GPU stayed empty. Scale-to-zero and swap suffered most, so the comparison was unfair to them. It was found by
  reading the timeline of a swap run with many timeouts.
* **Fix.** Making room for a cold start now reserves the slot. Three new test cases cover it. All runs of
  scale-to-zero and swap were thrown away and measured again.
* **Kept results.** Cold start, wake-up, pod kill and rolling update use one model, and always-on never evicts. The bug
  could not affect them.

## 16. One hour of tests ran while the laptop was in standby
* **Problem.** The fix in entry 11 only stops the laptop from *entering* standby. It was already in standby when the
  new script started, and stayed there from 22:01:40 to 23:01:14. Programs kept running, but the CPU may have been
  limited. Affected: cold start, wake-up, pod kill, rolling update, and always-on bursty runs 1 and 2.
* **Check.** One cold start of Qwen2.5 after standby took 52.1 s, against 45.6 to 50.4 s during standby. That shows no
  slowdown, but one start is not enough proof.
* **Fix.** The affected tests were measured again with the laptop awake, and the old runs were removed. Cold starts were
  about 10% slower than in standby (51.3 s against 46.0 s with the default loader). The two always-on runs answered
  exactly the same number of requests as before.
* **Not affected.** All runs of scale-to-zero, swap and HOT/WARM/COLD, and the other four always-on runs.

## 17. Closing the editor stopped the experiments
* **Problem.** The experiments were a child process of the editor. Closing it stopped them in the middle of a run.
* **Fix.** Finished runs are saved one by one, so only the current run was lost. The experiments now run as a systemd
  unit inside WSL2, which does not depend on the editor.

## 18. Two sessions were mixed in the idle-timeout sweep
* **Problem.** The 15 s point was going to be reused from the policy comparison of the night before. It looked worse than
  both 3 s and 45 s. Cold starts had been about 5 s slower that night, and the models began the runs in other states.
* **Fix.** 15 s was measured again in the same session as the other timeouts. The policy comparison keeps its own runs,
  which were all made in one night, except always-on, which has no cold starts during a run.

## 19. GPU snapshots do not work on this machine
* **Idea.** A fourth state: save the whole running process, with its GPU memory, to disk. vLLM 0.36 has
  `vllm snapshot` for this. It uses CRIU for the process and NVIDIA's `cuda-checkpoint` for the GPU.
* **Test.** One privileged pod with the vLLM image and a small PyTorch program that holds GPU memory.
* **Result.** `criu check` reports "Looks good". `cuda-checkpoint` fails at the first step: `--get-state`, `lock`,
  `checkpoint`, `restore` and `unlock` all return `CUDA_ERROR_UNKNOWN` (Windows driver 610.91, WSL2). GPU memory stayed at
  893 MiB, and the program kept running.
* **Decision.** The state is not part of the project. `vllm snapshot` needs this step, so it was not tried further.

## 20. Running `make all` a second time blocked the cluster
* **Problem.** The setup restarted k3s every time. After that, the operator and the router stayed in `Pending` with
  "Insufficient cpu", although almost no CPU was reserved.
* **Cause.** `systemctl daemon-reload` had set the CPU weight of running pods back to the systemd default of 100. The
  restarted kubelet read this as 2,537 millicores for each pod. Four such pods need more than the 4 CPUs of the machine.
* **Fix.** k3s is only restarted if one of its settings changed. After such a restart, the running pods are created
  again, which gives them the right weight. Both cases were tested.

## 21. A better rule for full RAM did not make the results better
* **Problem.** In one HOT/WARM/COLD run of experiment 1 the typical wait was 27.6 s, against about 0.5 s in the other two.
  The most popular model had been stopped because it was the one unused for longest.
* **Change.** The least popular WARM model is now stopped first. Eight new test cases cover the rule. Four of them fail
  with the old code. Experiments 1 and 6 were measured again.
* **Result.** Experiment 1 looked like a clear success with bursty traffic: the mean typical wait fell from 9.6 s to
  0.49 s. Experiment 6 did not confirm it. With the same settings, one of its runs had a typical wait of 17.5 s again.
* **Cause.** Every stop decision was checked against the recorded states. In 64 of 72 stops with bursty traffic there was
  at most one WARM model to choose from, so the rule could not change anything. Three runs per setting are too few to
  separate a small effect from the normal differences between sessions.
* **Kept.** The new rule stays, and the README shows both rules side by side (experiment 7).
* **Not recorded again.** The Grafana recording was made with the old rule.

## 22. Browsers on the same laptop changed the measurements
* **Problem 1.** During four always-on runs a browser used up to about 280 MiB of GPU memory. `nvidia-smi` counts all
  programs, so always-on seemed to need more memory than it does.
* **Problem 2.** At 18:21 another browser was opened. From then on full starts took 84 to 108 s instead of about 60 s, and
  62 requests in the first three runs of experiment 6 hit the 3-minute limit of the router. Windows had about 1 GB of
  free RAM and moved thousands of memory pages per second. After the browser was closed, this stopped, and the next
  starts took 48 to 67 s.
* **Fix.** All affected runs were measured again with the browsers closed: four always-on runs, the third fast-switching
  run of HOT/WARM/COLD, and all of experiment 6. A script logged every 30 seconds that no browser was open. The
  runs were chosen by the time the browser was open, not by their result.
