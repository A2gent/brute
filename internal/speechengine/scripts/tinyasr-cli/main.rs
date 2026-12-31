use std::process::ExitCode;

const DETECT_SECONDS: usize = 60;

fn transcribe(args: &[String]) -> Result<String, String> {
    let [model, vad, lid, pcm, language] = args else {
        return Err("usage: brute-tinyasr <model.tzf> <silero_vad.onnx> <tinylid.bin> <16k-mono.s16le> <language|auto>".into());
    };
    let read = |path: &String| std::fs::read(path).map_err(|e| format!("{path}: {e}"));
    let threads = std::thread::available_parallelism().map_or(1, |n| n.get().min(4));

    let mut models = tinyasr::Models::load_file(model, vad)?;
    models.set_threads(threads);
    let audio: Vec<f32> = read(pcm)?
        .chunks_exact(2)
        .map(|b| i16::from_le_bytes([b[0], b[1]]) as f32 / 32768.0)
        .collect();

    let language = if language == "auto" {
        let mut detector = tinyasr::lid::Model::from_file(lid)?;
        detector.set_vad(&read(vad)?)?;
        detector.set_threads(threads);
        let head = &audio[..audio.len().min(DETECT_SECONDS * tinyasr::SAMPLE_RATE as usize)];
        match detector.detect(head, &models.langs()) {
            Some((code, _)) => code,
            None => models.langs()[0].to_string(),
        }
    } else {
        language.clone()
    };

    let mut transcription = tinyasr::Transcription::new(&models, &language, tinyasr::DEFAULT_BEAM)?;
    transcription.push(&audio);
    transcription.finish();
    let mut text = String::new();
    for word in transcription.flatten() {
        if !word.join && !text.is_empty() {
            text.push(' ');
        }
        text.push_str(&word.text);
    }
    Ok(text)
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match transcribe(&args) {
        Ok(text) => {
            println!("{text}");
            ExitCode::SUCCESS
        }
        Err(error) => {
            eprintln!("{error}");
            ExitCode::FAILURE
        }
    }
}
