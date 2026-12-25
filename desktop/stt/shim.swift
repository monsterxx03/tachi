// tachi 的麦克风采集垫片（Swift 侧，macOS 12+）。
//
// 职责只有一件事：把麦克风录成 16 kHz 单声道 Int16 样本交给 Go 侧的本地语音引擎
// （Silero VAD + SenseVoice），并同步提供就绪首帧检测、实时音量和轻提示音。
//
// ⚠ **为什么是 AVCaptureSession 而不是 AVAudioEngine**（踩出来的坑，别换回去）：
// AVAudioEngine 的 IO 周期采样率取自**输出设备**，而蓝牙耳机输入 16 k、输出 44.1 k，
// 切到 HFP 时会静默掉帧。AVCaptureSession.startRunning 会等待设备切好 profile，
// 再配合下面的「等第一帧真实音频到达再返回就绪」，确保界面亮红点时麦克风真的已经开始收音。
//
// ⚠ 麦克风需要 NSMicrophoneUsageDescription（build/darwin/Info.plist 与 Info.dev.plist）。
import Foundation
import AVFoundation
import AppKit

// recordSampleRate 是交回给 Go 的采样率（与 badge 的 16 kHz PCM 及 Silero VAD / SenseVoice 一致）。
private let recordSampleRate: Double = 16000

// recordMaxSamples 是垫片自己的硬上限（120 秒），防止上层漏调 Stop 时无限涨内存。
private let recordMaxSamples = Int(recordSampleRate) * 120

// firstFrameTimeoutSeconds 等待首帧音频到达的上限（覆盖蓝牙 HFP 慢切换，同时避免坏设备死等）。
private let firstFrameTimeoutSeconds: Double = 2.5

// readyChimeVolume 是「可以开始说了」提示音的轻柔音量。
private let readyChimeVolume: Float = 0.35

// 音量计 dBFS 映射区间：低于 -52 dBFS 视为静音（0），达到 -10 dBFS 视为满格（1）。
private let levelFloorDB: Double = -52.0
private let levelCeilDB: Double = -10.0
private let levelDecayFactor: Float = 0.72

// recordTarget 是交给识别引擎的格式（16 kHz 单声道 Int16）。
private let recordTarget = AVAudioFormat(commonFormat: .pcmFormatInt16,
                                        sampleRate: recordSampleRate,
                                        channels: 1,
                                        interleaved: true)

// recordQueue 是采样回调跑的串行队列；转换器只在这条队列上被碰，无需额外加锁。
private let recordQueue = DispatchQueue(label: "tachi.stt.record")

private let recordLock = NSLock()
nonisolated(unsafe) private var recordSession: AVCaptureSession?
nonisolated(unsafe) private var recordSamples: [Int16] = []
nonisolated(unsafe) private var recordLevel: Float = 0
// recordSink 必须是**强引用**：setSampleBufferDelegate 存的是 weak，这个字段一没，回调就会静默停止。
nonisolated(unsafe) private var recordSink: RecordSink?

// tachi_stt_mic_status 回答麦克风的授权状态：
//   1 = 有权限   0 = 还没问过（该弹一次窗）   2 = 被拒了/被系统策略挡住（只能去系统设置里改）
@_cdecl("tachi_stt_mic_status")
public func tachiSTTMicStatus() -> Int32 {
    if #available(macOS 14.0, *) {
        switch AVAudioApplication.shared.recordPermission {
        case .granted: return 1
        case .denied: return 2
        case .undetermined: return 0
        @unknown default: return 2
        }
    }
    switch AVCaptureDevice.authorizationStatus(for: .audio) {
    case .authorized: return 1
    case .notDetermined: return 0
    default: return 2
    }
}

// tachi_stt_mic_ask 弹一次权限询问（系统弹窗）并等用户点完，超时返回 0。
@_cdecl("tachi_stt_mic_ask")
public func tachiSTTMicAsk(_ timeoutSeconds: Double) -> Int32 {
    let semaphore = DispatchSemaphore(value: 0)
    if #available(macOS 14.0, *) {
        AVAudioApplication.requestRecordPermission { _ in semaphore.signal() }
    } else {
        AVCaptureDevice.requestAccess(for: .audio) { _ in semaphore.signal() }
    }
    if semaphore.wait(timeout: .now() + timeoutSeconds) == .timedOut {
        return 0
    }
    return tachiSTTMicStatus()
}

// tachi_stt_record_start 开始采集，并等到收到第一帧真实音频后再返回 1（最多等 firstFrameTimeoutSeconds）。
// 这样界面切到「正在录音」的那一刻，麦克风已经真的在收音，不再吞掉用户刚开口的前几个字。
@_cdecl("tachi_stt_record_start")
public func tachiSTTRecordStart() -> Int32 {
    recordLock.lock()
    let already = recordSession != nil
    recordLock.unlock()
    if already { return 1 }

    if tachiSTTMicStatus() != 1 { return 0 }

    guard let device = AVCaptureDevice.default(for: .audio),
          let input = try? AVCaptureDeviceInput(device: device) else { return 0 }
    let session = AVCaptureSession()
    guard session.canAddInput(input) else { return 0 }
    session.addInput(input)

    let firstFrameSem = DispatchSemaphore(value: 0)
    let sink = RecordSink(firstFrameSem: firstFrameSem)
    let output = AVCaptureAudioDataOutput()
    output.setSampleBufferDelegate(sink, queue: recordQueue)
    guard session.canAddOutput(output) else { return 0 }
    session.addOutput(output)

    recordLock.lock()
    recordSamples = []
    recordLevel = 0
    recordLock.unlock()

    session.startRunning()
    guard session.isRunning else { return 0 }

    // 关键：等待第一块真实音频回调落地后再宣告就绪（蓝牙切换 HFP 往往在 startRunning 后还要晚几百毫秒）。
    let gotFirstFrame = firstFrameSem.wait(timeout: .now() + firstFrameTimeoutSeconds) == .success
    guard gotFirstFrame else {
        session.stopRunning()
        recordQueue.sync {}
        recordLock.lock()
        recordSamples = []
        recordLevel = 0
        recordLock.unlock()
        _ = sink
        return 0
    }

    recordLock.lock()
    recordSession = session
    recordSink = sink
    recordLock.unlock()
    return 1
}

// tachi_stt_record_stop 结束采集，把攒下的样本交出去（由 tachi_stt_free_samples 释放）。
@_cdecl("tachi_stt_record_stop")
public func tachiSTTRecordStop(_ samples: UnsafeMutablePointer<UnsafeMutablePointer<Int16>?>?,
                               _ count: UnsafeMutablePointer<Int>?,
                               _ rate: UnsafeMutablePointer<Double>?) -> Int32 {
    recordLock.lock()
    let session = recordSession
    let sink = recordSink
    recordSession = nil
    recordLevel = 0
    recordLock.unlock()
    guard let session = session else { return 0 }

    // 会话先停，再等回调把队排空，避免丢掉松手前的最后几十毫秒语音。
    session.stopRunning()
    recordQueue.sync {}

    recordLock.lock()
    let got = recordSamples
    recordSamples = []
    recordLevel = 0
    recordLock.unlock()
    _ = sink

    count?.pointee = got.count
    rate?.pointee = recordSampleRate
    guard !got.isEmpty else {
        samples?.pointee = nil
        return 1
    }
    let buffer = UnsafeMutablePointer<Int16>.allocate(capacity: got.count)
    buffer.initialize(from: got, count: got.count)
    samples?.pointee = buffer
    return 1
}

// tachi_stt_record_drain 取走自上次调用以来新采集的样本（不停止采集），给常驻监听的轮询用。
// 未在录音时返回 0；在录音但这段没有新样本时返回 1 和空（count = 0）。
@_cdecl("tachi_stt_record_drain")
public func tachiSTTRecordDrain(_ samples: UnsafeMutablePointer<UnsafeMutablePointer<Int16>?>?,
                                _ count: UnsafeMutablePointer<Int>?) -> Int32 {
    recordLock.lock()
    let active = recordSession != nil
    let got = recordSamples
    recordSamples.removeAll(keepingCapacity: true)
    recordLock.unlock()
    guard active else { return 0 }
    count?.pointee = got.count
    guard !got.isEmpty else {
        samples?.pointee = nil
        return 1
    }
    let buffer = UnsafeMutablePointer<Int16>.allocate(capacity: got.count)
    buffer.initialize(from: got, count: got.count)
    samples?.pointee = buffer
    return 1
}

// tachi_stt_record_level 返回当前录音音量（0.0..1.0），供前端画实时跳动的收音指示器。
@_cdecl("tachi_stt_record_level")
public func tachiSTTRecordLevel() -> Float {
    recordLock.lock()
    defer { recordLock.unlock() }
    if recordSession == nil {
        recordLevel = 0
        return 0
    }
    let cur = recordLevel
    recordLevel *= levelDecayFactor
    if recordLevel < 0.01 {
        recordLevel = 0
    }
    return cur
}

// tachi_stt_play_ready_chime 异步播一声轻柔的系统「叮」提示音，告诉用户麦克风已就绪可以开口。
@_cdecl("tachi_stt_play_ready_chime")
public func tachiSTTPlayReadyChime() {
    DispatchQueue.main.async {
        let sound = NSSound(named: NSSound.Name("Tink"))
            ?? NSSound(contentsOfFile: "/System/Library/Sounds/Tink.aiff", byReference: true)
        guard let sound = sound else { return }
        sound.volume = readyChimeVolume
        sound.stop()
        sound.play()
    }
}

// tachi_stt_free_samples 释放 tachi_stt_record_stop 交出去的样本。
@_cdecl("tachi_stt_free_samples")
public func tachiSTTFreeSamples(_ samples: UnsafeMutablePointer<Int16>?) {
    samples?.deallocate()
}

private func computeNormalizedLevel(_ ptr: UnsafePointer<Int16>, count: Int) -> Float {
    guard count > 0 else { return 0 }
    var sumSq: Double = 0
    for i in 0..<count {
        let v = Double(ptr[i]) / 32768.0
        sumSq += v * v
    }
    let rms = sqrt(sumSq / Double(count))
    if rms <= 1e-6 { return 0 }
    let db = 20.0 * log10(rms)
    let norm = (db - levelFloorDB) / (levelCeilDB - levelFloorDB)
    return Float(max(0.0, min(1.0, norm)))
}

// RecordSink 把会话交来的每一块音频转成 16 kHz 单声道 Int16，接在记录后面并更新实时音量。
private final class RecordSink: NSObject, AVCaptureAudioDataOutputSampleBufferDelegate {
    private var converter: AVAudioConverter?
    private var converterRate: Double = 0
    private let firstFrameSem: DispatchSemaphore
    private var signaledFirst = false

    init(firstFrameSem: DispatchSemaphore) {
        self.firstFrameSem = firstFrameSem
        super.init()
    }

    func captureOutput(_ output: AVCaptureOutput,
                       didOutput sampleBuffer: CMSampleBuffer,
                       from connection: AVCaptureConnection) {
        guard let target = recordTarget else { return }
        let frames = CMSampleBufferGetNumSamples(sampleBuffer)
        guard frames > 0,
              let description = CMSampleBufferGetFormatDescription(sampleBuffer),
              let asbd = CMAudioFormatDescriptionGetStreamBasicDescription(description),
              let source = AVAudioFormat(streamDescription: asbd),
              let input = AVAudioPCMBuffer(pcmFormat: source, frameCapacity: AVAudioFrameCount(frames))
        else { return }
        input.frameLength = AVAudioFrameCount(frames)
        guard CMSampleBufferCopyPCMDataIntoAudioBufferList(sampleBuffer, at: 0,
                                                          frameCount: Int32(frames),
                                                          into: input.mutableAudioBufferList) == noErr else { return }

        if converter == nil || converterRate != source.sampleRate {
            converter = AVAudioConverter(from: source, to: target)
            converterRate = source.sampleRate
        }
        guard let converter = converter else { return }

        let ratio = recordSampleRate / source.sampleRate
        let capacity = AVAudioFrameCount(Double(frames) * ratio) + 32
        guard let out = AVAudioPCMBuffer(pcmFormat: target, frameCapacity: capacity) else { return }

        var supplied = false
        var conversionError: NSError?
        converter.convert(to: out, error: &conversionError) { _, status in
            if supplied {
                status.pointee = .noDataNow
                return nil
            }
            supplied = true
            status.pointee = .haveData
            return input
        }
        guard conversionError == nil, out.frameLength > 0, let channel = out.int16ChannelData else { return }

        let converted = Int(out.frameLength)
        let lvl = computeNormalizedLevel(channel[0], count: converted)

        recordLock.lock()
        if lvl > recordLevel {
            recordLevel = lvl
        }
        if recordSamples.count < recordMaxSamples {
            let room = min(converted, recordMaxSamples - recordSamples.count)
            recordSamples.append(contentsOf: UnsafeBufferPointer(start: channel[0], count: room))
        }
        recordLock.unlock()

        if !signaledFirst {
            signaledFirst = true
            firstFrameSem.signal()
        }
    }
}
