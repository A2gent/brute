# Heavy command slots

Agent sessions cost almost no CPU. Godot, Blender, long Python checks and test suites do. Slots limit those commands, not the sessions, so more sessions can think and edit while heavy work queues.

```sh
brute slot run --cores 2 --timeout 30m -- blender -b scene.blend   # waits for 2 free cores, then runs
brute slot status                                                  # used cores and their holders
```

- **Budget:** core count minus 4. Set another number in Caesar, Concurrency → Heavy commands, or write it to `~/.local/share/aagent/heavy-slots/capacity`; it applies without a restart.
- **Order:** for its first 2 minutes a waiter takes all its slots at once or none, so small jobs may pass it. After that it keeps the queue and collects slots as they free up, so a large request is not starved.
- **Memory:** while other jobs run, `brute slot run` and the Blender tool also wait for 3 GB of free memory plus 1 GB per other job younger than 30 seconds. The wait lasts 2 minutes at most, then one job per 30 seconds starts anyway. A job waiting for memory keeps neither the queue nor slots. `A2GENT_HEAVY_MEMORY_FLOOR_MB` changes the floor, 0 turns it off, and it is off inside git hooks. In Go code use `AcquireWithMemory` only where the caller holds no other lock, otherwise `Acquire`.
- **Crash safety:** slots are `flock` files. The kernel frees them when the holder dies.
- **Nested commands:** children get `A2GENT_HEAVY_SLOT_HELD=1` and never wait for their own parent.
- **Time limit:** `--timeout` starts after the wait, stops the whole process group and exits with 124. An outer tool timeout still counts the wait, so run long queues in the background.
- **Off switch:** `A2GENT_HEAVY_SLOTS_DIR=off`. Slots are not available on Windows.
- **API:** `GET /concurrency` returns `heavy_slots` with holders and the number of waiting commands. `PUT /concurrency` takes an optional `heavy_slot_capacity`: from 1 to the core count, 0 restores the default, a missing field changes nothing.

Slots are voluntary: a command started directly, without `brute slot` or a project wrapper, is not limited. Brute's own Blender tool uses them. Rebel-reval implements the same protocol in `tools/heavy_slots.py`; change both together.

## Load thresholds

The CPU and GPU thresholds that hold queued sessions compare a smoothed value: the mean load of each 10-second interval, averaged over about 30 seconds. RAM is compared as measured.

Code: `internal/heavyslot`, `cmd/aagent/cmd_slot.go`, `internal/http/concurrency_resources.go`.
