# Local Speech Engines

Brute exposes a Go package at `internal/speechengine` for on-device speech-to-text (STT) and text-to-speech (TTS). Processing stays local; first model download is allowed and handled by the upstream runtimes.

## Engine IDs

| ID | Type | Runtime | Default model / voice |
| --- | --- | --- | --- |
| `parakeet` | STT | mlx-audio (Python, macOS arm64) | `mlx-community/parakeet-tdt-0.6b-v3` |
| `moonshine` | STT | mlx-audio (Python, macOS arm64) | `UsefulSensors/moonshine-base` |
| `whisperkit` | STT | WhisperKit native CLI (macOS) | `large-v3_turbo` |
| `tinyasr` | STT | Rust CLI built from Telegram's TinyASR (macOS, Linux; CPU) | `en-ru-uk` |
| `kokoro` | TTS | mlx-audio (Python, macOS arm64) | `mlx-community/Kokoro-82M-bf16` / `af_heart` |
| `qwen3_tts` | TTS | mlx-audio (Python, macOS arm64) | `mlx-community/Qwen3-TTS-12Hz-1.7B-CustomVoice-8bit` / `Ryan` |
| `voxcpm2_tts` | TTS | mlx-audio (Python, macOS arm64) | `mlx-community/VoxCPM2-8bit` / voice design prompt |
| `phonon_tts` | TTS | `ptts` (Python, CPU) | `gradium/phonon-31m-en` / `Easton` |
| `kitten_tts` | TTS | `kittenml` + ONNX Runtime (Python, CPU) | `KittenML/kitten-tts-2-mini` / `Eleanor` |

Legacy `whisper_cpp` remains available through the same endpoint. In Caesar, open **Speech**, which splits **Local models** from **Cloud models (OpenRouter)**. Local STT defaults to Parakeet for both microphone and meeting transcription. TTS defaults to Piper; explicit local selections never fall back to cloud services. Cloud OpenRouter models appear only when an OpenRouter API key is configured in Providers, and they are used only when selected (`openrouter:<model-id>`). Existing explicit `whisper_stt` tool calls continue to use whisper.cpp.

`POST /speech/transcribe` accepts optional multipart `engine`; omission uses `AAGENT_STT_ENGINE`. `POST /speech/completion` accepts `model: "kokoro"`, `"qwen3_tts"`, `"silero_tts"`, `"phonon_tts"`, `"kitten_tts"`, or `"voxcpm2_tts"`; omission uses `AAGENT_TTS_ENGINE`. Agent tools: `stt`, `kokoro_tts`, `qwen3_tts`.

## Go API

```go
text, err := speechengine.Transcribe(ctx, "parakeet", audioPath, speechengine.TranscribeOptions{
    Language: "en",
    Prompt:   "optional context",
})

wav, err := speechengine.Synthesize(ctx, "kokoro", "Hello from A²gent.")
wav, err := speechengine.SynthesizeWithLanguage(ctx, "qwen3_tts", "Привет", "ru")

if speechengine.Available("kokoro") {
    // python runtime is configured on this macOS host (models may still need download)
}
```

### Transcribe options

- `Language` - BCP-47 prefix (`en`, `ru`, …). Empty means auto/default.
- `TranslateToEnglish` - supported only by `whisperkit`.
- `Prompt` - passed to WhisperKit as `--prompt` (conditioning context). Parakeet/Moonshine ignore prompt and autodetect language.
- `Profile` - `meeting` selects a larger WhisperKit model.

### Synthesize language mapping

- `kokoro` - maps `en` → `a`, `es` → `e`, `fr` → `f`, `hi` → `h`, `it` → `i`, `pt` → `p`, `ja` → `j`, `zh` → `z`. Unsupported codes (e.g. `ru`) return `ErrUnsupportedLanguage`.
- `qwen3_tts` - maps ISO codes to Qwen language names (`en` → `English`, `ru` → `Russian`, …).

### Capability matrix

| Engine | Languages | Translate to English |
| --- | --- | --- |
| parakeet | 25 EU languages (v3), autodetect | no |
| moonshine | English only | no |
| whisperkit | Whisper language set | yes |
| tinyasr | 75 languages in 38 packs, detected within the selected pack | no |
| kokoro | multilingual via `lang_code` | n/a |
| qwen3_tts | multilingual via CustomVoice `language` | n/a |

## Environment variables

| Variable | Purpose |
| --- | --- |
| `AAGENT_STT_ENGINE` | Default STT engine (`parakeet`) |
| `AAGENT_TTS_ENGINE` | Default TTS engine (`piper_tts`) |
| `AAGENT_WHISPERKIT_BIN` | WhisperKit CLI path (Caesar setting) |
| `PIPER_MODEL` | Legacy Piper voice/model |
| `AAGENT_WHISPER_LANGUAGE` | Default language for Whisper engines only |
| `AAGENT_WHISPER_TRANSLATE` | Translate to English with Whisper engines only |
| `AAGENT_SPEECH_PYTHON` | Python executable with mlx-audio installed |
| `AAGENT_SPEECH_MLX_SCRIPT` | Override path to `local-speech-mlx.py` (must exist; otherwise the embedded copy is used) |
| `AAGENT_SPEECH_PARAKEET_MODEL` | Parakeet Hugging Face repo id |
| `AAGENT_SPEECH_MOONSHINE_MODEL` | Moonshine Hugging Face repo id |
| `AAGENT_SPEECH_WHISPERKIT_BIN` | `whisperkit-cli` or `argmax-cli` path |
| `AAGENT_SPEECH_WHISPERKIT_MODEL` | WhisperKit `--model` value |
| `AAGENT_SPEECH_TINYASR_MODEL` | TinyASR language pack (e.g. `en-ru-uk`, `hu-fi-et`) |
| `AAGENT_SPEECH_WHISPERKIT_MEETING_MODEL` | WhisperKit model when `Profile=meeting` |
| `AAGENT_SPEECH_KOKORO_MODEL` | Kokoro model repo id |
| `AAGENT_SPEECH_KOKORO_VOICE` | Kokoro voice preset (e.g. `af_heart`) |
| `AAGENT_SPEECH_KOKORO_LANG_CODE` | Kokoro language code (e.g. `a`) |
| `AAGENT_SPEECH_QWEN3_TTS_MODEL` | Qwen3-TTS CustomVoice model repo id |
| `AAGENT_SPEECH_QWEN3_TTS_VOICE` | Qwen3-TTS speaker name (e.g. `Ryan`) |
| `AAGENT_SPEECH_QWEN3_TTS_LANG_CODE` | Qwen3-TTS language hint (e.g. `English`) |
| `AAGENT_SPEECH_VOXCPM2_TTS_MODEL` | VoxCPM2 model repo id (`mlx-community/VoxCPM2-8bit` or `-4bit`) |
| `AAGENT_SPEECH_VOXCPM2_TTS_INSTRUCT` | VoxCPM2 voice design prompt (e.g. `A calm adult woman with a clear, natural voice`) |
| `AAGENT_SPEECH_PHONON_TTS_MODEL` | Phonon model repo id |
| `AAGENT_SPEECH_PHONON_TTS_VOICE` | Phonon voice (`Easton` or `default`) |
| `AAGENT_SPEECH_KITTEN_TTS_MODEL` | Kitten TTS model repo id |
| `AAGENT_SPEECH_KITTEN_TTS_VOICE` | Kitten TTS voice (e.g. `Eleanor`); falls back to the language's first voice when it does not speak the requested language |
| `AAGENT_SPEECH_QWEN3_TTS_STYLE_GENDER` | Optional style: `male` / `female` (1.7B CustomVoice instruct) |
| `AAGENT_SPEECH_QWEN3_TTS_STYLE_PITCH` | Optional style: `low` / `medium` / `high` |
| `AAGENT_SPEECH_QWEN3_TTS_STYLE_EMOTION` | Optional style: `calm`, `happy`, `excited`, `sad`, `angry`, `serious`, `whisper` |
| `AAGENT_SPEECH_QWEN3_TTS_STYLE_SPEED` | Optional rate: `very_slow`, `slow`, `fast`, `very_fast` |
| `AAGENT_SPEECH_QWEN3_TTS_STYLE_EXTRA` | Optional free-form text appended to the composed `instruct` string |

Brute does **not** run `pip install` during requests. Install dependencies ahead of time.

## Setup (macOS / Apple Silicon arm64)

mlx-audio engines require **Apple Silicon (arm64)**. Intel Macs can still use `whisperkit`.

```bash
brew install python ffmpeg whisperkit-cli
python3 -m venv .venv-speech
source .venv-speech/bin/activate
python -m pip install 'mlx-audio[stt,tts]==0.5.4' 'misaki[en]'
export AAGENT_SPEECH_PYTHON="$PWD/.venv-speech/bin/python"
./scripts/local-speech-check.sh
```

The mlx-audio 0.5.4 wheel includes all four model implementations. Model IDs were checked against Hugging Face; inference with downloaded weights still needs a host smoke test. The first download requires internet, but audio and text are processed on-device.

Point Go at your Python if it is not on PATH:

```bash
export AAGENT_SPEECH_PYTHON="$(which python3)"
```

## Helper script

`internal/speechengine/scripts/local-speech-mlx.py` is embedded by the Go package and materialized to a private temp file per invocation. The helper redirects mlx-audio progress prints to stderr so stdout stays a single JSON line. Override with `AAGENT_SPEECH_MLX_SCRIPT` only when pointing at an explicit on-disk copy for development:

```bash
python3 internal/speechengine/scripts/local-speech-mlx.py stt --engine parakeet --audio sample.wav --model mlx-community/parakeet-tdt-0.6b-v3
python3 internal/speechengine/scripts/local-speech-mlx.py tts --engine kokoro --text "Hello" --output /tmp/out.wav \
  --model mlx-community/Kokoro-82M-bf16 --voice af_heart --lang-code a
python3 internal/speechengine/scripts/local-speech-mlx.py tts --engine qwen3_tts --text "Hello" --output /tmp/out.wav \
  --model mlx-community/Qwen3-TTS-12Hz-1.7B-CustomVoice-8bit --voice Ryan --language English
```

WhisperKit example (upstream `argmax-cli` / `whisperkit-cli`; transcript is read from the JSON report, not stdout):

```bash
whisperkit-cli transcribe --audio-path sample.wav --model large-v3_turbo --report --report-path /tmp/wk-report
# optional conditioning context:
whisperkit-cli transcribe --audio-path sample.wav --model large-v3_turbo --prompt "Speaker names:" --report --report-path /tmp/wk-report
```

## Model download

First use of mlx-audio or WhisperKit downloads weights into the upstream cache (typically `~/.cache/huggingface` for mlx-audio and WhisperKit’s model store). Plan disk space accordingly:

- Parakeet v3 ≈ 600 MB
- Moonshine base ≈ 250 MB
- Kokoro bf16 ≈ 330 MB
- Qwen3-TTS CustomVoice 1.7B 8-bit ≈ 1–2 GB
- WhisperKit large-v3 ≈ 600 MB–1.5 GB depending on variant
- TinyASR ≈ 30-40 MB per language pack

## Errors

Common sentinel errors from the package:

- `ErrPythonNotConfigured` - set `AAGENT_SPEECH_PYTHON`
- `ErrMLXScriptNotFound` - script missing; set `AAGENT_SPEECH_MLX_SCRIPT`
- `ErrWhisperKitNotConfigured` - install CLI or set `AAGENT_SPEECH_WHISPERKIT_BIN`
- `ErrWhisperKitReportMissing` - CLI ran but no JSON report was written (stdout is not used as fallback)
- `ErrTranslationNotSupported` - translation requested for parakeet/moonshine
- `ErrUnsupportedLanguage` - e.g. non-English language with moonshine, or `ru` with kokoro
- `ErrEmptyTranscript` / `ErrEmptyText` - no usable output

Cancellation propagates via the passed `context.Context`.

## Silero TTS (Russian MVP)

The `silero_tts` engine uses the official `snakers4/silero-models` Torch Hub entry point for Russian synthesis. It currently supports the Russian `v4_ru`, `v5_ru`, and `v5_5_ru` checkpoints, speakers `aidar`, `baya`, `kseniya`, `xenia`, and `random`, 8/16/24/48 kHz output, plus the `put_accent` and `put_yo` controls. The default is `v5_5_ru` / `xenia` / 48 kHz. First use downloads the selected checkpoint through Torch Hub.

This first working implementation requires an available Python interpreter with PyTorch and the Silero Hub dependencies (`torch`, `torchaudio`, `omegaconf`, and `numpy`). It generates a complete WAV before returning it; streamed chunk playback and a Python-free runtime are not implemented yet. In Caesar, select **Silero TTS (Russian)** under **Speech** to make it the default engine and configure its options.

## Phonon 31M, Kitten TTS 2 Mini, VoxCPM2

All three run from the managed speech venv through `local-speech-mlx.py`, download weights into the Hugging Face hub cache on first use, and return a 16-bit mono WAV. The mlx-audio runtime install also installs `ptts`, `kittenml`, `soundfile`, and `onnxruntime>=1.20`; on a venv created before these engines existed, press **Retry** on the mlx-audio runtime dependency to add them (the engine row reports the missing package).

| Engine | Languages | Output | Download | Speed on Apple Silicon (measured, warm cache) |
|---|---|---|---|---|
| `phonon_tts` (`phonon-tts` subcommand) | English only; other text falls back to Piper / macOS Say in `/speech/completion` | 24 kHz | ~65 MB | 6 s of audio in ~0.4 s (~1 s with process start) |
| `kitten_tts` (`kitten-tts` subcommand) | en, de, es, it, pt, ru, hi, da, fi, fr, ko, nl, sv, sw, tr | 24 kHz | ~100 MB | 7 s of audio in ~0.8 s warm, 2-6 s with process start |
| `voxcpm2_tts` (`tts --engine voxcpm2_tts`) | 30 languages, detected from the text | 48 kHz | ~3 GB | 7 s of audio in ~7 s including model load |

- Kitten voices are per language: the configured voice is used when it speaks the requested language, otherwise the language's first voice. Japanese is disabled because `kittenml` needs the separately built `pyopenjtalk` package for it.
- VoxCPM2 has no fixed speakers; `AAGENT_SPEECH_VOXCPM2_TTS_INSTRUCT` describes the voice so separate calls sound alike. `mlx-audio` 0.5.4 already ships the model, so the pin is unchanged.
- Caesar lists the engines under **Speech** with **Make default** and **Test engine**; model, voice, and prompt are env-only for now.

## TinyASR (Telegram)

`tinyasr` runs [TinyASR](https://github.com/dkaraush/tinyasr) (Apache 2.0) on the CPU, without Python. Install it on **Speech > Dependencies**: Brute fetches the library sources at a pinned commit, builds the small CLI from `internal/speechengine/scripts/tinyasr-cli` with cargo (Rust is installed through Homebrew when missing) and keeps only the binary in `<data>/speech/tinyasr/bin`.

- Language packs come from `TelegramMessenger/TinyASR` on Hugging Face at a pinned revision, on first use. Update `tinyASRCommit` and `tinyASRModelRevision` together, because the model format changes between releases.
- One recording is recognized in one language, detected from its first minute among the languages of the selected pack. Speech that switches languages is better served by Parakeet or WhisperKit.
- An explicit `language` outside the selected pack switches to a pack that knows it.
- FFmpeg is required to decode audio.
