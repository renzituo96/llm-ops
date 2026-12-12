package collector

import (
	"math"
	"testing"
)

func TestParseNvidiaSMICSV(t *testing.T) {
	raw := `0, NVIDIA A100-SXM4-80GB, GPU-aaaa-1111, 88, 76, 65536, 81920, 69, 310.50, 400.00, [Not Supported]
1, NVIDIA RTX 4090, GPU-bbbb-2222, 12, 9, 18432, 24576, 54, 120.25, 450.00, 42`

	gpus, err := ParseNvidiaSMICSV(raw)
	if err != nil {
		t.Fatalf("ParseNvidiaSMICSV failed: %v", err)
	}
	if len(gpus) != 2 {
		t.Fatalf("expected 2 GPUs, got %d", len(gpus))
	}
	if gpus[0].Vendor != "nvidia" || gpus[0].Index != "0" || gpus[0].MemUsedMiB != 65536 || gpus[0].MemTotalMiB != 81920 {
		t.Fatalf("unexpected GPU 0: %+v", gpus[0])
	}
	if gpus[0].MemUsedRatio != 0.8 {
		t.Fatalf("expected GPU 0 mem ratio 0.8, got %v", gpus[0].MemUsedRatio)
	}
	if gpus[0].FanSpeedPct != -1 {
		t.Fatalf("expected unsupported fan speed to parse as -1, got %v", gpus[0].FanSpeedPct)
	}
	if gpus[1].FanSpeedPct != 42 || gpus[1].TemperatureC != 54 {
		t.Fatalf("unexpected GPU 1: %+v", gpus[1])
	}
}

func TestParseRocmSMIJSON(t *testing.T) {
	raw := `{
		"card0": {
			"Unique ID": "0x4bab550a209aefc3",
			"Temperature (Sensor edge) (C)": "46.0",
			"Temperature (Sensor junction) (C)": "55.0",
			"Fan speed (%)": "35",
			"Max Graphics Package Power (W)": "241.0",
			"Average Graphics Package Power (W)": "185.5",
			"GPU use (%)": "92",
			"GPU Memory Read/Write Activity (%)": "64",
			"VRAM Total Memory (B)": "51522830336",
			"VRAM Total Used Memory (B)": "25761415168",
			"Card Series": "AMD Radeon Graphics",
			"GFX Version": "gfx1100"
		},
		"system": {
			"PID1001": "python3, 1, 25761415168, 0, 50",
			"PID9999": "unknown, 0, 0, 0, unknown"
		}
	}`

	gpus, err := ParseRocmSMIJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseRocmSMIJSON failed: %v", err)
	}
	if len(gpus) != 1 {
		t.Fatalf("expected 1 AMD GPU, got %d", len(gpus))
	}
	g := gpus[0]
	if g.Vendor != "amd" || g.Index != "0" || g.UUID != "0x4bab550a209aefc3" {
		t.Fatalf("unexpected AMD GPU identity: %+v", g)
	}
	if g.UtilGPU != 92 || g.UtilMem != 64 || g.TemperatureC != 46 || g.PowerDrawW != 185.5 || g.PowerLimitW != 241 || g.FanSpeedPct != 35 {
		t.Fatalf("unexpected AMD GPU telemetry: %+v", g)
	}
	if math.Abs(g.MemUsedRatio-0.5) > 0.001 {
		t.Fatalf("expected VRAM ratio ~0.5, got %v", g.MemUsedRatio)
	}
	if g.ComputeProcCnt != 1 {
		t.Fatalf("expected 1 active compute process (ignoring unknown 0-VRAM PID), got %d", g.ComputeProcCnt)
	}
}
