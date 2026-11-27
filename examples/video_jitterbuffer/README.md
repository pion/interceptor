# video_jitterbuffer
video_jitterbuffer shows a dynamic jitter buffer adapting to a video stream whose encoding changes with the network, as when an SFU moves a subscriber between simulcast or SVC layers. It plays one simulated stream through three buffers side by side and compares how often they stall and how much delay they add.

## Instructions
### run main.go
```
go run ./examples/video_jitterbuffer
```

The simulation runs faster than real time, finishes in under a second and gives the same output every run.

### the scenario
- The video is 30 fps at 90 kHz, with three layers: low 0.25 Mbps, mid 0.8 Mbps and high 2.5 Mbps. Keyframes are three times the size of other frames and are sent every 2 seconds and on every layer switch.
- The bottleneck link starts at 1.2 Mbps, rises to 5 Mbps at 4 s, falls to 0.6 Mbps from 20 s to 27 s, then recovers. It drops packets that would queue for more than 200 ms.
- The SFU sees the link capacity 300 ms late. It switches down at once when the current layer no longer fits, and switches up only after the link has had room for 2 seconds.
- On top of that the network sometimes delivers nothing for 40 to 140 ms, as Wi-Fi does while retransmitting. These holds are the jitter that the buffers have to cover.

### the buffers
All three use `WithDynamicLength` and `WithTargetDuration(150 * time.Millisecond)`, so each aims to hold 150 ms of video. They differ in how they turn that into a number of packets:

- `fixed` uses `WithConstantBitrate` with the starting layer's bitrate and is never updated, as if it never learned about encoding changes.
- `signaled` starts the same way, but calls `SetTargetBitrate` with the new layer's bitrate when the first packet of that layer arrives. This stands in for an SFU notification or a layer allocation header extension.
- `measured` uses `WithClockRate` and sizes itself from the packet rate it measures in RTP timestamps, with no signal at all.

Playout follows the RTP timestamps. While a buffer holds more than its target length, playout runs 5% faster to bring the delay back down.

### reading the output
Every 2 seconds the program logs the link capacity, the layer being received, and for each buffer its state and `packets held/target length`. It also logs layer switches, bitrate updates, underflows and rebuffers as they happen. At the end it prints a summary of underflows, time spent stalled, and mean latency from capture to playout.

What to look for:
- **Switching up to the high layer:** `fixed` keeps a target sized for the mid layer, about 50 ms of high-layer video. It underflows on network holds that `signaled` and `measured` ride through, and it only catches up slowly as underflows grow its length.
- **Switching down to the low layer:** the same mid-layer target now covers about half a second of low-layer video, so `fixed` adds that much delay.
- **`measured`** gets to the same targets as `signaled` without being told, but its average needs about two seconds of the new layer to settle; watch its target after the switch at 29.4 s. `signaled` changes its target the moment the switch arrives.
- **Congestion at 20 s:** every buffer underflows. The bitrate change never interrupts playout; it only sets the length the buffer refills to.

### with the interceptor
In a `ReceiverInterceptor`, `WithTargetBitrate` gives each remote stream its own setter, which plays the role of `SetTargetBitrate` in this example:

```go
jitterbuffer.NewInterceptor(
	jitterbuffer.WithBufferOptions(jitterbuffer.WithTargetDuration(150*time.Millisecond)),
	jitterbuffer.WithTargetBitrate(func(info *interceptor.StreamInfo, set func(bps int)) {
		// Keep set and call it whenever this stream's layer changes.
	}),
)
```

With `WithTargetDuration` but without `WithTargetBitrate`, the buffers size themselves from stream time like `measured`, because the interceptor sets each buffer's clock rate from its stream.
