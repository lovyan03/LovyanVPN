import Foundation
import AVFoundation
import CoreAudio
import AudioToolbox
import CoreGraphics
import Darwin
import os

// リモートマイク連携 ランタイム (UDP + CoreAudio / AVAudioEngine):
// - 送信側 (RemoteMicSender): initiator (接続元) でマイク音声を録音し、feth* 限定 UDP で送信。
//   手動開始に加え、明示オプトインの「自動連動待機 (.standby)」で接続先の入力需要に応じた自動起動・自動停止に対応。
// - 受信側 (RemoteMicReceiver): responder (接続先) で feth* 限定 UDP を待機し、
//   音声セッション中のみ仮想出力デバイスへ再生。CoreAudio プロセス API で外部入力クライアントを監視する。

public struct AudioOutputDeviceInfo: Equatable, Identifiable {
    public let id: AudioObjectID
    public let uid: String
    public let name: String
    public let outputChannels: Int
    public let inputChannels: Int
    public let sampleRate: Double
    public let isVirtual: Bool

    public var isPreferredLovyanMic: Bool {
        uid == RemoteMicConstants.defaultVirtualDeviceUID
    }
}

public enum RemoteMicAudioDevices {
    private static func getString(_ id: AudioObjectID, _ selector: AudioObjectPropertySelector) -> String {
        var addr = AudioObjectPropertyAddress(
            mSelector: selector,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var cfStr: Unmanaged<CFString>?
        var size = UInt32(MemoryLayout<Unmanaged<CFString>?>.size)
        guard AudioObjectGetPropertyData(id, &addr, 0, nil, &size, &cfStr) == noErr,
              let s = cfStr?.takeRetainedValue() else { return "" }
        return s as String
    }

    private static func getChannels(_ id: AudioObjectID, _ scope: AudioObjectPropertyScope) -> Int {
        var addr = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyStreamConfiguration,
            mScope: scope,
            mElement: kAudioObjectPropertyElementMain
        )
        var size: UInt32 = 0
        guard AudioObjectGetPropertyDataSize(id, &addr, 0, nil, &size) == noErr, size > 0 else { return 0 }
        let raw = UnsafeMutableRawPointer.allocate(byteCount: Int(size), alignment: MemoryLayout<AudioBufferList>.alignment)
        defer { raw.deallocate() }
        guard AudioObjectGetPropertyData(id, &addr, 0, nil, &size, raw) == noErr else { return 0 }
        let abl = UnsafeMutableAudioBufferListPointer(raw.assumingMemoryBound(to: AudioBufferList.self))
        return abl.reduce(0) { $0 + Int($1.mNumberChannels) }
    }

    public static func getSampleRate(_ id: AudioObjectID) -> Double {
        var addr = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyNominalSampleRate,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var sr: Float64 = 48000.0
        var size = UInt32(MemoryLayout<Float64>.size)
        guard AudioObjectGetPropertyData(id, &addr, 0, nil, &size, &sr) == noErr, sr > 0 else { return 48000.0 }
        return sr
    }

    private static func getTransportType(_ id: AudioObjectID) -> UInt32 {
        var addr = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyTransportType,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var val: UInt32 = 0
        var size = UInt32(MemoryLayout<UInt32>.size)
        guard AudioObjectGetPropertyData(id, &addr, 0, nil, &size, &val) == noErr else { return 0 }
        return val
    }

    public static func isDeviceAlive(_ id: AudioObjectID) -> Bool {
        var addr = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyDeviceIsAlive,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var alive: UInt32 = 0
        var size = UInt32(MemoryLayout<UInt32>.size)
        guard AudioObjectGetPropertyData(id, &addr, 0, nil, &size, &alive) == noErr else { return false }
        return alive != 0
    }

    /// 仮想ループバック出力候補のみを列挙する (実スピーカー・USB ヘッドセット等の物理機器は含めない)。
    public static func listVirtualLoopbackDevices() -> [AudioOutputDeviceInfo] {
        var addr = AudioObjectPropertyAddress(
            mSelector: kAudioHardwarePropertyDevices,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var size: UInt32 = 0
        guard AudioObjectGetPropertyDataSize(AudioObjectID(kAudioObjectSystemObject), &addr, 0, nil, &size) == noErr, size > 0 else {
            return []
        }
        let count = Int(size) / MemoryLayout<AudioObjectID>.size
        var ids = [AudioObjectID](repeating: 0, count: count)
        guard AudioObjectGetPropertyData(AudioObjectID(kAudioObjectSystemObject), &addr, 0, nil, &size, &ids) == noErr else {
            return []
        }
        var out: [AudioOutputDeviceInfo] = []
        for id in ids {
            let outCh = getChannels(id, kAudioObjectPropertyScopeOutput)
            let inCh = getChannels(id, kAudioObjectPropertyScopeInput)
            guard outCh > 0 && inCh > 0 else { continue }
            let uid = getString(id, kAudioDevicePropertyDeviceUID)
            guard !uid.isEmpty else { continue }
            let transport = getTransportType(id)
            guard transport == kAudioDeviceTransportTypeVirtual else { continue }
            let name = getString(id, kAudioObjectPropertyName)
            let sr = getSampleRate(id)
            out.append(AudioOutputDeviceInfo(id: id, uid: uid, name: name, outputChannels: outCh, inputChannels: inCh, sampleRate: sr, isVirtual: true))
        }
        return out.sorted { a, b in
            if a.isPreferredLovyanMic != b.isPreferredLovyanMic { return a.isPreferredLovyanMic }
            return a.name < b.name
        }
    }

    public static func findDevice(uid: String) -> AudioOutputDeviceInfo? {
        listVirtualLoopbackDevices().first { $0.uid == uid }
    }

    /// CoreAudio プロセス API を用いて、対象仮想デバイスの入力ストリームを使用中の外部プロセスが存在するか判定する。
    /// 取得自体に失敗した場合 (または macOS 14.2 未満) は valid=false を返し、呼び出し側がフェイルクローズ (需要なし) へ倒せるようにする。
    public static func hasExternalInputClient(deviceID: AudioObjectID, excludingPID: pid_t = getpid()) -> (valid: Bool, active: Bool) {
        guard #available(macOS 14.2, *) else {
            return (false, false)
        }
        var listAddr = AudioObjectPropertyAddress(
            mSelector: kAudioHardwarePropertyProcessObjectList,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var size: UInt32 = 0
        guard AudioObjectGetPropertyDataSize(AudioObjectID(kAudioObjectSystemObject), &listAddr, 0, nil, &size) == noErr else {
            return (false, false)
        }
        let count = Int(size) / MemoryLayout<AudioObjectID>.size
        if count == 0 { return (true, false) }
        var procs = [AudioObjectID](repeating: 0, count: count)
        guard AudioObjectGetPropertyData(AudioObjectID(kAudioObjectSystemObject), &listAddr, 0, nil, &size, &procs) == noErr else {
            return (false, false)
        }

        var otherProcessCount = 0
        var otherReadableCount = 0
        for procObj in procs {
            var pidAddr = AudioObjectPropertyAddress(
                mSelector: kAudioProcessPropertyPID,
                mScope: kAudioObjectPropertyScopeGlobal,
                mElement: kAudioObjectPropertyElementMain
            )
            var pidVal: Int32 = -1
            var pidSize = UInt32(MemoryLayout<Int32>.size)
            guard AudioObjectGetPropertyData(procObj, &pidAddr, 0, nil, &pidSize, &pidVal) == noErr else {
                otherProcessCount += 1
                continue
            }
            if pid_t(pidVal) == excludingPID { continue }
            otherProcessCount += 1

            var runInAddr = AudioObjectPropertyAddress(
                mSelector: kAudioProcessPropertyIsRunningInput,
                mScope: kAudioObjectPropertyScopeGlobal,
                mElement: kAudioObjectPropertyElementMain
            )
            var runIn: UInt32 = 0
            var runInSize = UInt32(MemoryLayout<UInt32>.size)
            guard AudioObjectGetPropertyData(procObj, &runInAddr, 0, nil, &runInSize, &runIn) == noErr else {
                continue
            }
            otherReadableCount += 1
            guard runIn != 0 else { continue }

            var devAddr = AudioObjectPropertyAddress(
                mSelector: kAudioProcessPropertyDevices,
                mScope: kAudioObjectPropertyScopeInput,
                mElement: kAudioObjectPropertyElementMain
            )
            var devSize: UInt32 = 0
            guard AudioObjectGetPropertyDataSize(procObj, &devAddr, 0, nil, &devSize) == noErr, devSize > 0 else { continue }
            let devCount = Int(devSize) / MemoryLayout<AudioObjectID>.size
            var devs = [AudioObjectID](repeating: 0, count: devCount)
            guard AudioObjectGetPropertyData(procObj, &devAddr, 0, nil, &devSize, &devs) == noErr else { continue }
            if devs.contains(deviceID) {
                return (true, true)
            }
        }
        return (otherProcessCount == 0 || otherReadableCount > 0, false)
    }
}

// MARK: - UDP ソケットヘルパー (feth インターフェース限定)

private enum TunnelUDPSocket {
    static let maxDrainPacketsPerEvent = 64

    static func makeBoundSocket(localIP: String, port: UInt16, ifaceName: String) throws -> Int32 {
        let fd = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP)
        guard fd >= 0 else {
            throw NSError(domain: "RemoteMic", code: Int(errno), userInfo: [NSLocalizedDescriptionKey: "UDP ソケットを作成できない (errno=\(errno))"])
        }
        var one: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &one, socklen_t(MemoryLayout<Int32>.size))

        // feth インターフェースへ明示的に固定し、物理 NIC への漏洩を防ぐ (解決失敗時は続行しない)
        var ifIdx = if_nametoindex(ifaceName)
        guard ifIdx > 0 else {
            close(fd)
            throw NSError(domain: "RemoteMic", code: Int(ENXIO), userInfo: [NSLocalizedDescriptionKey: "インターフェース \(ifaceName) を解決できません"])
        }
        let rc = setsockopt(fd, IPPROTO_IP, IP_BOUND_IF, &ifIdx, socklen_t(MemoryLayout<UInt32>.size))
        if rc != 0 {
            let err = errno
            close(fd)
            throw NSError(domain: "RemoteMic", code: Int(err), userInfo: [NSLocalizedDescriptionKey: "\(ifaceName) へのインターフェース固定に失敗 (errno=\(err))"])
        }

        let flags = fcntl(fd, F_GETFL, 0)
        guard flags >= 0, fcntl(fd, F_SETFL, flags | O_NONBLOCK) == 0 else {
            let err = errno
            close(fd)
            throw NSError(domain: "RemoteMic", code: Int(err), userInfo: [NSLocalizedDescriptionKey: "ノンブロッキング設定に失敗 (errno=\(err))"])
        }

        var sin = sockaddr_in()
        sin.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        sin.sin_family = sa_family_t(AF_INET)
        sin.sin_port = port.bigEndian
        guard localIP.withCString({ inet_pton(AF_INET, $0, &sin.sin_addr) }) == 1 else {
            close(fd)
            throw NSError(domain: "RemoteMic", code: 22, userInfo: [NSLocalizedDescriptionKey: "無効なローカル IP: \(localIP)"])
        }
        let bindRC = withUnsafePointer(to: &sin) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                bind(fd, sa, socklen_t(MemoryLayout<sockaddr_in>.size))
            }
        }
        if bindRC != 0 {
            let err = errno
            close(fd)
            throw NSError(domain: "RemoteMic", code: Int(err), userInfo: [NSLocalizedDescriptionKey: "\(localIP):\(port) の bind に失敗 (errno=\(err))"])
        }
        return fd
    }

    static func makeSockaddr(ip: String, port: UInt16) -> sockaddr_in? {
        var sin = sockaddr_in()
        sin.sin_len = UInt8(MemoryLayout<sockaddr_in>.size)
        sin.sin_family = sa_family_t(AF_INET)
        sin.sin_port = port.bigEndian
        guard ip.withCString({ inet_pton(AF_INET, $0, &sin.sin_addr) }) == 1 else { return nil }
        return sin
    }

    @discardableResult
    static func send(_ fd: Int32, data: Data, to addr: sockaddr_in) -> Bool {
        var dst = addr
        return data.withUnsafeBytes { raw in
            guard let base = raw.baseAddress else { return false }
            let n = withUnsafePointer(to: &dst) { ptr in
                ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                    sendto(fd, base, data.count, 0, sa, socklen_t(MemoryLayout<sockaddr_in>.size))
                }
            }
            return n == data.count
        }
    }
}

private func randomNonZeroUInt64() -> UInt64 {
    var v: UInt64 = 0
    for _ in 0..<8 {
        if SecRandomCopyBytes(kSecRandomDefault, MemoryLayout<UInt64>.size, &v) == errSecSuccess, v != 0 {
            return v
        }
    }
    return UInt64.random(in: 1...UInt64.max)
}

private func monotonicNow() -> Double {
    ProcessInfo.processInfo.systemUptime
}

private func machTicksToSeconds(_ ticks: UInt64) -> Double {
    var tb = mach_timebase_info_data_t()
    mach_timebase_info(&tb)
    guard tb.denom > 0 else { return 0 }
    return (Double(ticks) * Double(tb.numer) / Double(tb.denom)) / 1_000_000_000.0
}

private func hidIdleSeconds() -> Double {
    let anyEvent = CGEventType(rawValue: ~0)!
    return CGEventSource.secondsSinceLastEventType(.combinedSessionState, eventType: anyEvent)
}

// MARK: - 多チャンネル入力のモノラル変換ヘルパー

public enum RemoteMicPCMConverter {
    /// 任意チャンネル数の Float32 PCM バッファを 1ch 非インターリーブ Float32 へダウンミックスする。
    /// VoiceProcessingIO 等が返す 8ch + ChannelLayout バッファを直接 AVAudioConverter に渡すと無音になる問題を回避する。
    public static func downmixToMono(_ buffer: AVAudioPCMBuffer, monoFormat: AVAudioFormat) -> AVAudioPCMBuffer? {
        let frameCount = Int(buffer.frameLength)
        let chCount = Int(buffer.format.channelCount)
        guard frameCount > 0, chCount > 0, buffer.format.commonFormat == .pcmFormatFloat32 else { return nil }
        guard let out = AVAudioPCMBuffer(pcmFormat: monoFormat, frameCapacity: buffer.frameLength),
              let dst = out.floatChannelData?[0] else { return nil }
        out.frameLength = buffer.frameLength

        if buffer.format.isInterleaved {
            guard let src = buffer.floatChannelData?[0] else { return nil }
            if chCount == 1 {
                memcpy(dst, src, frameCount * MemoryLayout<Float>.size)
            } else {
                let inv = 1.0 / Float(chCount)
                for i in 0..<frameCount {
                    var sum: Float = 0
                    let base = i * chCount
                    for c in 0..<chCount {
                        sum += src[base + c]
                    }
                    dst[i] = sum * inv
                }
            }
        } else {
            guard let ptrs = buffer.floatChannelData else { return nil }
            if chCount == 1 {
                memcpy(dst, ptrs[0], frameCount * MemoryLayout<Float>.size)
            } else {
                let inv = 1.0 / Float(chCount)
                for i in 0..<frameCount {
                    var sum: Float = 0
                    for c in 0..<chCount {
                        sum += ptrs[c][i]
                    }
                    dst[i] = sum * inv
                }
            }
        }
        return out
    }
}

// MARK: - 送信側ランタイム (initiator / 接続元)

public enum RemoteMicRuntimeState: Equatable {
    case idle
    case standby
    case connecting
    case active
    case error(String)
}

public final class RemoteMicSender {
    public struct Stats: Equatable {
        public var state: RemoteMicRuntimeState = .idle
        public var inputLevel: Float = 0.0
        public var packetsSent: UInt64 = 0
        public var acksReceived: UInt64 = 0
        public var muted: Bool = false
        public var standbyEnabled: Bool = false
        public var detail: String = ""
    }

    public var onUpdate: ((Stats) -> Void)?

    private let queue = DispatchQueue(label: "com.lovyan03.lovyanvpn.remotemic.sender")
    private var sockFD: Int32 = -1
    private var readSource: DispatchSourceRead?
    private var timerSource: DispatchSourceTimer?
    private var audioEngine: AVAudioEngine?
    private var captureGeneration: UInt64 = 0

    private var key: RemoteMicKey?
    private var destAddr: sockaddr_in?
    private var ifaceSummary: String = ""
    private var sampleRate: UInt32 = RemoteMicConstants.defaultSampleRate
    private var frameSamples: UInt16 = 480
    private var useVoiceProcessing: Bool = true

    // 自動連動待機 (standby) 状態
    private var standbyEnabled: Bool = false
    private var standbyNonce: UInt64 = 0
    private var lastStandbySentAt: Double = 0
    private var lastStandbyAckAt: Double = 0
    private var lastStandbyDemandGen: UInt64 = 0
    private var autoStopEnabled: Bool = true

    // アクティブ録音セッション状態
    private var autoStartedSession: Bool = false
    private var clientNonce: UInt64 = 0
    private var sessionID: UInt64 = 0
    private var seq: UInt64 = 0
    private var ackTracker = MicAckTracker()
    private var demandTracker = MicDemandTracker(autoStarted: false, autoStopEnabled: true)
    private var startedAt: Double = 0
    private var recordingStartedAt: Double = 0
    private var lastAckAt: Double = 0
    private var pendingPCM: [Int16] = []

    private var stats = Stats()
    private let muteLock = NSLock()
    private var _muted: Bool = false

    public init() {}

    deinit {
        if let engine = audioEngine {
            engine.inputNode.removeTap(onBus: 0)
            engine.stop()
            audioEngine = nil
        }
        timerSource?.cancel()
        timerSource = nil
        if let src = readSource {
            src.cancel()
            readSource = nil
            sockFD = -1
        } else if sockFD >= 0 {
            close(sockFD)
            sockFD = -1
        }
    }

    public var isRunning: Bool {
        queue.sync {
            switch stats.state {
            case .standby, .connecting, .active: return true
            case .idle, .error: return false
            }
        }
    }

    public var isStreaming: Bool {
        queue.sync { stats.state == .connecting || stats.state == .active }
    }

    public func setMuted(_ muted: Bool) {
        muteLock.lock()
        _muted = muted
        muteLock.unlock()
        queue.async { [weak self] in
            guard let self else { return }
            self.stats.muted = muted
            self.emitUpdate()
        }
    }

    /// 手動で送信を開始する。autoStopOnDemandEnd=true の場合、接続先側で入力使用を観測した後に終了したら自動停止する。
    public func start(
        targetIP: String,
        port: UInt16 = RemoteMicConstants.defaultPort,
        key: RemoteMicKey,
        sampleRate: UInt32 = RemoteMicConstants.defaultSampleRate,
        voiceProcessing: Bool = true,
        autoStopOnDemandEnd: Bool = true
    ) {
        queue.async { [weak self] in
            guard let self else { return }
            self.stopLocked(reason: .userStop, notifyPeer: false, nextState: .idle, detail: "")
            self.requestAuthAndBeginLocked(
                targetIP: targetIP,
                port: port,
                key: key,
                sampleRate: sampleRate,
                voiceProcessing: voiceProcessing,
                enterStandby: false,
                autoStopOnDemandEnd: autoStopOnDemandEnd
            )
        }
    }

    /// 自動連動待機モード (.standby) に入る。接続先側で外部アプリが仮想マイクを開いたときだけ自動で録音・送信し、閉じたら停止して待機へ戻る。
    public func startStandby(
        targetIP: String,
        port: UInt16 = RemoteMicConstants.defaultPort,
        key: RemoteMicKey,
        sampleRate: UInt32 = RemoteMicConstants.defaultSampleRate,
        voiceProcessing: Bool = true
    ) {
        queue.async { [weak self] in
            guard let self else { return }
            self.stopLocked(reason: .userStop, notifyPeer: false, nextState: .idle, detail: "")
            self.requestAuthAndBeginLocked(
                targetIP: targetIP,
                port: port,
                key: key,
                sampleRate: sampleRate,
                voiceProcessing: voiceProcessing,
                enterStandby: true,
                autoStopOnDemandEnd: true
            )
        }
    }

    public func stop(reason: RemoteMicByeReason = .userStop, notifyPeer: Bool = true, detail: String = "") {
        queue.async { [weak self] in
            self?.stopLocked(reason: reason, notifyPeer: notifyPeer, nextState: .idle, detail: detail)
        }
    }

    private func requestAuthAndBeginLocked(
        targetIP: String,
        port: UInt16,
        key: RemoteMicKey,
        sampleRate: UInt32,
        voiceProcessing: Bool,
        enterStandby: Bool,
        autoStopOnDemandEnd: Bool
    ) {
        switch AVCaptureDevice.authorizationStatus(for: .audio) {
        case .authorized:
            beginSocketAndModeLocked(
                targetIP: targetIP, port: port, key: key,
                sampleRate: sampleRate, voiceProcessing: voiceProcessing,
                enterStandby: enterStandby, autoStopOnDemandEnd: autoStopOnDemandEnd
            )
        case .denied, .restricted:
            stats = Stats(state: .error("マイクへのアクセスが許可されていません。システム設定 → プライバシーとセキュリティ → マイク で LovyanVPN を許可してください"), detail: "")
            emitUpdate()
        case .notDetermined:
            captureGeneration &+= 1
            let gen = captureGeneration
            stats = Stats(state: .connecting, muted: readMuted(), standbyEnabled: enterStandby, detail: "マイクへのアクセス許可を確認中…")
            emitUpdate()
            AVCaptureDevice.requestAccess(for: .audio) { [weak self] granted in
                self?.queue.async { [weak self] in
                    guard let self, self.captureGeneration == gen, self.stats.state == .connecting else { return }
                    if granted {
                        self.beginSocketAndModeLocked(
                            targetIP: targetIP, port: port, key: key,
                            sampleRate: sampleRate, voiceProcessing: voiceProcessing,
                            enterStandby: enterStandby, autoStopOnDemandEnd: autoStopOnDemandEnd
                        )
                    } else {
                        self.stats = Stats(state: .error("マイクへのアクセスが拒否されました。システム設定 → プライバシーとセキュリティ → マイク で LovyanVPN を許可してください"), detail: "")
                        self.emitUpdate()
                    }
                }
            }
        @unknown default:
            beginSocketAndModeLocked(
                targetIP: targetIP, port: port, key: key,
                sampleRate: sampleRate, voiceProcessing: voiceProcessing,
                enterStandby: enterStandby, autoStopOnDemandEnd: autoStopOnDemandEnd
            )
        }
    }

    private func beginSocketAndModeLocked(
        targetIP: String,
        port: UInt16,
        key: RemoteMicKey,
        sampleRate: UInt32,
        voiceProcessing: Bool,
        enterStandby: Bool,
        autoStopOnDemandEnd: Bool
    ) {
        let ifaces = discoverTunnelIPv4s()
        guard let iface = ifaces.first(where: { $0.contains(ip: targetIP) }) else {
            stats = Stats(state: .error("トンネル (feth) のサブネット内に宛先 \(targetIP) が見つかりません"), detail: "")
            emitUpdate()
            return
        }
        guard let dst = TunnelUDPSocket.makeSockaddr(ip: targetIP, port: port) else {
            stats = Stats(state: .error("宛先 IP が不正です: \(targetIP)"), detail: "")
            emitUpdate()
            return
        }
        guard RemoteMicConstants.supportedSampleRates.contains(sampleRate) else {
            stats = Stats(state: .error("非対応のサンプルレート: \(sampleRate)"), detail: "")
            emitUpdate()
            return
        }

        let fd: Int32
        do {
            fd = try TunnelUDPSocket.makeBoundSocket(localIP: iface.ip, port: 0, ifaceName: iface.name)
        } catch {
            stats = Stats(state: .error(error.localizedDescription), detail: "")
            emitUpdate()
            return
        }

        self.sockFD = fd
        self.key = key
        self.destAddr = dst
        self.ifaceSummary = "\(iface.name) (\(iface.ip)) → \(targetIP):\(port)"
        self.sampleRate = sampleRate
        self.frameSamples = RemoteMicConstants.frameSamples(for: sampleRate)
        self.useVoiceProcessing = voiceProcessing
        self.standbyEnabled = enterStandby
        self.autoStopEnabled = autoStopOnDemandEnd
        self.standbyNonce = randomNonZeroUInt64()
        self.lastStandbySentAt = 0
        self.lastStandbyAckAt = 0
        self.lastStandbyDemandGen = 0

        self.setupSocketReadLocked(fd: fd)
        self.setupTimerLocked()

        if enterStandby {
            self.stats = Stats(
                state: .standby,
                muted: self.readMuted(),
                standbyEnabled: true,
                detail: "自動連動待機中 (\(self.ifaceSummary))"
            )
            self.emitUpdate()
            self.sendStandbyLocked()
        } else {
            self.beginAudioSessionLocked(autoStarted: false)
        }
    }

    private func beginAudioSessionLocked(autoStarted: Bool) {
        self.autoStartedSession = autoStarted
        // 古い standbyAck の遅延・再送による誤再起動を防ぐため待機 nonce を無効化
        self.standbyNonce = 0
        self.clientNonce = randomNonZeroUInt64()
        self.sessionID = 0
        self.seq = 0
        self.ackTracker.reset()
        self.demandTracker = MicDemandTracker(autoStarted: autoStarted, autoStopEnabled: autoStopEnabled)
        self.pendingPCM.removeAll(keepingCapacity: true)
        self.startedAt = monotonicNow()
        self.lastAckAt = self.startedAt

        self.stats.state = .connecting
        self.stats.inputLevel = 0
        self.stats.standbyEnabled = self.standbyEnabled
        self.stats.detail = autoStarted
            ? "接続先のマイク要求を検知 — 接続中…"
            : "\(ifaceSummary) へ接続中…"
        self.emitUpdate()
        self.sendHelloLocked()
    }

    private func endAudioSessionReturnToStandbyLocked(reason: RemoteMicByeReason, detail: String) {
        captureGeneration &+= 1
        if sockFD >= 0, sessionID != 0, let key, let dst = destAddr {
            let bye = RemoteMicCodec.encode(.bye(sessionID: sessionID, reason: reason.rawValue), key: key)
            TunnelUDPSocket.send(sockFD, data: bye, to: dst)
            TunnelUDPSocket.send(sockFD, data: bye, to: dst)
        }
        if let engine = audioEngine {
            engine.inputNode.removeTap(onBus: 0)
            engine.stop()
            audioEngine = nil
        }
        sessionID = 0
        seq = 0
        pendingPCM.removeAll(keepingCapacity: false)
        if standbyEnabled && sockFD >= 0 {
            stats.state = .standby
            stats.inputLevel = 0
            stats.standbyEnabled = true
            stats.detail = detail.isEmpty ? "自動連動待機中 (マイクオフ)" : detail
            emitUpdate()
            sendStandbyLocked()
        } else {
            stopLocked(reason: reason, notifyPeer: false, nextState: .idle, detail: detail)
        }
    }

    private func readMuted() -> Bool {
        muteLock.lock()
        defer { muteLock.unlock() }
        return _muted
    }

    private func sendStandbyLocked() {
        guard sockFD >= 0, let key, let dst = destAddr else { return }
        // 毎回の待機照会に新しい nonce を使い、古い遅延・重複 standbyAck での誤起動を防ぐ
        standbyNonce = randomNonZeroUInt64()
        let caps = RemoteMicStandbyCaps.autoStart | RemoteMicStandbyCaps.autoStop
        let pkt = RemoteMicPacket.standby(clientNonce: standbyNonce, capabilities: caps, lastDemandGen: lastStandbyDemandGen)
        let data = RemoteMicCodec.encode(pkt, key: key)
        TunnelUDPSocket.send(sockFD, data: data, to: dst)
        lastStandbySentAt = monotonicNow()
    }

    private func sendHelloLocked() {
        guard sockFD >= 0, let key, let dst = destAddr else { return }
        let pkt = RemoteMicPacket.hello(clientNonce: clientNonce, sampleRate: sampleRate, frameSamples: frameSamples, autoStart: autoStartedSession)
        let data = RemoteMicCodec.encode(pkt, key: key)
        TunnelUDPSocket.send(sockFD, data: data, to: dst)
    }

    private func setupSocketReadLocked(fd: Int32) {
        let src = DispatchSource.makeReadSource(fileDescriptor: fd, queue: queue)
        src.setEventHandler { [weak self] in
            self?.drainIncomingLocked()
        }
        src.setCancelHandler {
            close(fd)
        }
        src.resume()
        self.readSource = src
    }

    private func setupTimerLocked() {
        let t = DispatchSource.makeTimerSource(queue: queue)
        t.schedule(deadline: .now() + .milliseconds(250), repeating: .milliseconds(250))
        t.setEventHandler { [weak self] in
            self?.onTickLocked()
        }
        t.resume()
        self.timerSource = t
    }

    private func onTickLocked() {
        let now = monotonicNow()
        switch stats.state {
        case .standby:
            if now - lastStandbySentAt >= RemoteMicConstants.standbyIntervalSec {
                sendStandbyLocked()
            }
            if lastStandbyAckAt > 0 && (now - lastStandbyAckAt) <= RemoteMicConstants.standbyPeerTTLSec {
                stats.detail = "自動連動待機中 (接続先と連携OK・マイクオフ)"
            } else {
                stats.detail = "自動連動待機中 (接続先の受信待機を確認中…)"
            }
            emitUpdate()

        case .connecting:
            if now - startedAt >= RemoteMicConstants.handshakeTimeoutSec {
                if standbyEnabled {
                    endAudioSessionReturnToStandbyLocked(reason: .userStop, detail: "自動連動待機中 (接続応答タイムアウト)")
                } else {
                    stopLocked(reason: .userStop, notifyPeer: false, nextState: .error("受信側から応答がありません (2秒タイムアウト)。受信側が待機済みか・共有鍵が一致しているか確認してください"), detail: "")
                }
            } else {
                sendHelloLocked()
            }

        case .active:
            if now - recordingStartedAt >= RemoteMicConstants.maxContinuousRecordSec {
                // 30 分上限に達したら自動待機へ戻さず完全停止し、同じ需要での即再開を防ぐ
                stopLocked(reason: .maxDuration, notifyPeer: true, nextState: .idle, detail: "連続録音の上限 (30分) に達したため録音・自動待機を停止しました")
            } else if now - lastAckAt >= RemoteMicConstants.ackTimeoutSec {
                stopLocked(reason: .userStop, notifyPeer: true, nextState: .error("受信側の応答が途絶えたため録音を自動停止しました (手動で再開してください)"), detail: "")
            } else {
                emitUpdate()
            }

        default:
            break
        }
    }

    private func drainIncomingLocked() {
        guard sockFD >= 0, let key else { return }
        var buf = [UInt8](repeating: 0, count: 2048)
        for _ in 0..<TunnelUDPSocket.maxDrainPacketsPerEvent {
            guard sockFD >= 0 else { break }
            var from = sockaddr_in()
            var fromLen = socklen_t(MemoryLayout<sockaddr_in>.size)
            let n = withUnsafeMutablePointer(to: &from) { ptr in
                ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                    recvfrom(sockFD, &buf, buf.count, 0, sa, &fromLen)
                }
            }
            if n <= 0 { break }
            if let dst = destAddr, (from.sin_addr.s_addr != dst.sin_addr.s_addr || from.sin_port != dst.sin_port) {
                continue
            }
            let data = Data(buf[0..<n])
            guard let pkt = RemoteMicCodec.decode(data, key: key) else { continue }

            switch pkt {
            case .standbyAck(let cn, let demandGen, let flags):
                guard stats.state == .standby, standbyEnabled, cn == standbyNonce else { continue }
                lastStandbyAckAt = monotonicNow()
                let demandValid = (flags & RemoteMicStandbyAckFlags.demandValid) != 0
                let demandActive = (flags & RemoteMicStandbyAckFlags.demandActive) != 0
                let deviceReady = (flags & RemoteMicStandbyAckFlags.deviceReady) != 0
                if demandGen > lastStandbyDemandGen {
                    lastStandbyDemandGen = demandGen
                }
                if demandValid && demandActive && deviceReady {
                    let idle = hidIdleSeconds()
                    if idle > RemoteMicConstants.hidIdleRejectSec {
                        stats.detail = "自動連動待機中 (無操作 \(Int(idle / 60)) 分超のため自動起動を抑止)"
                        emitUpdate()
                    } else {
                        beginAudioSessionLocked(autoStarted: true)
                    }
                }

            case .welcome(let cn, let sn, let sr, let fs):
                guard stats.state == .connecting,
                      cn == clientNonce,
                      sr == sampleRate,
                      fs == frameSamples else { continue }
                self.sessionID = sn
                self.startAudioCaptureLocked()

            case .ack(let sid, let ackSeq, let flags, let demandGen):
                guard stats.state == .active, sid == sessionID else { continue }
                if ackTracker.accept(ackSeq: ackSeq, lastSentSeq: seq) {
                    lastAckAt = monotonicNow()
                    stats.acksReceived += 1
                }
                let demandValid = (flags & RemoteMicAckFlags.demandValid) != 0
                let demandActive = (flags & RemoteMicAckFlags.demandActive) != 0
                if demandGen > lastStandbyDemandGen {
                    lastStandbyDemandGen = demandGen
                }
                switch demandTracker.observe(demandValid: demandValid, demandActive: demandActive, demandGen: demandGen) {
                case .keepRunning:
                    break
                case .stopNow(let msg):
                    endAudioSessionReturnToStandbyLocked(reason: .demandEnded, detail: msg)
                    return
                }

            case .bye(let sid, let reason):
                guard (stats.state == .active || stats.state == .connecting), sid == sessionID else { continue }
                let msg = (reason == RemoteMicByeReason.outputLost.rawValue)
                    ? "受信側の仮想マイク出力が消失したため録音を停止しました"
                    : "受信側が停止したため録音を停止しました"
                stopLocked(reason: .userStop, notifyPeer: false, nextState: .idle, detail: msg)
                return

            case .hello, .audio, .standby:
                continue
            }
        }
    }

    private func startAudioCaptureLocked() {
        captureGeneration &+= 1
        let gen = captureGeneration

        let engine = AVAudioEngine()
        let input = engine.inputNode
        if useVoiceProcessing {
            try? input.setVoiceProcessingEnabled(true)
        }
        let hwFormat = input.outputFormat(forBus: 0)
        guard hwFormat.sampleRate > 0, hwFormat.channelCount > 0 else {
            stopLocked(reason: .userStop, notifyPeer: true, nextState: .error("マイク入力フォーマットを取得できません (マイク権限を確認してください)"), detail: "")
            return
        }
        // VoiceProcessingIO 有効時は 8ch + ChannelLayout になることがあり、AVAudioConverter へ直接 8ch→1ch を渡すと無音になる。
        // そのため tap 内で先に自前ダウンミックスして 1ch Float32 に揃え、AVAudioConverter は 1ch→1ch リサンプルのみに使う。
        guard let monoFormat = AVAudioFormat(
            commonFormat: .pcmFormatFloat32,
            sampleRate: hwFormat.sampleRate,
            channels: 1,
            interleaved: false
        ), let targetFormat = AVAudioFormat(
            commonFormat: .pcmFormatFloat32,
            sampleRate: Double(sampleRate),
            channels: 1,
            interleaved: false
        ) else {
            stopLocked(reason: .userStop, notifyPeer: true, nextState: .error("音声フォーマットを初期化できません"), detail: "")
            return
        }
        let needsResample = abs(hwFormat.sampleRate - Double(sampleRate)) > 0.5
        let converter: AVAudioConverter?
        if needsResample {
            guard let conv = AVAudioConverter(from: monoFormat, to: targetFormat) else {
                stopLocked(reason: .userStop, notifyPeer: true, nextState: .error("音声フォーマット変換器を初期化できません"), detail: "")
                return
            }
            converter = conv
        } else {
            converter = nil
        }

        let targetSR = Double(sampleRate)
        let ratio = targetSR / hwFormat.sampleRate
        input.installTap(onBus: 0, bufferSize: 1024, format: hwFormat) { [weak self] buffer, _ in
            guard let self else { return }
            guard let monoBuf = RemoteMicPCMConverter.downmixToMono(buffer, monoFormat: monoFormat) else { return }
            let finalBuf: AVAudioPCMBuffer
            if let converter {
                let outCapacity = AVAudioFrameCount(max(64, Int(ceil(Double(monoBuf.frameLength) * ratio)) + 16))
                guard let outBuf = AVAudioPCMBuffer(pcmFormat: targetFormat, frameCapacity: outCapacity) else { return }
                var provided = false
                var convError: NSError?
                let status = converter.convert(to: outBuf, error: &convError) { _, outStatus in
                    if provided {
                        outStatus.pointee = .noDataNow
                        return nil
                    }
                    provided = true
                    outStatus.pointee = .haveData
                    return monoBuf
                }
                guard status != .error, outBuf.frameLength > 0 else { return }
                finalBuf = outBuf
            } else {
                finalBuf = monoBuf
            }
            guard let ch = finalBuf.floatChannelData?[0] else { return }
            let n = Int(finalBuf.frameLength)
            let muted = self.readMuted()
            var intSamples = [Int16](repeating: 0, count: n)
            var sumSq: Float = 0
            if !muted {
                for i in 0..<n {
                    let clamped = max(-1.0, min(1.0, ch[i]))
                    sumSq += clamped * clamped
                    intSamples[i] = Int16(max(-32768.0, min(32767.0, clamped * 32767.0)))
                }
            }
            let rms = n > 0 ? sqrt(sumSq / Float(n)) : 0
            self.queue.async { [weak self] in
                self?.enqueueCapturedSamplesLocked(intSamples, level: rms, generation: gen)
            }
        }

        do {
            try engine.start()
        } catch {
            input.removeTap(onBus: 0)
            stopLocked(reason: .userStop, notifyPeer: true, nextState: .error("マイク録音を開始できません: \(error.localizedDescription)"), detail: "")
            return
        }

        let now = monotonicNow()
        self.audioEngine = engine
        self.recordingStartedAt = now
        self.lastAckAt = now
        self.stats.state = .active
        self.stats.standbyEnabled = self.standbyEnabled
        self.stats.detail = autoStartedSession
            ? "自動連動で送信中 (\(sampleRate / 1000)kHz PCM)"
            : "送信中 (\(sampleRate / 1000)kHz PCM)"
        self.emitUpdate()
    }

    private func enqueueCapturedSamplesLocked(_ samples: [Int16], level: Float, generation: UInt64) {
        guard generation == captureGeneration, stats.state == .active, sockFD >= 0, let key, let dst = destAddr else { return }
        stats.inputLevel = level
        pendingPCM.append(contentsOf: samples)
        let fLen = Int(frameSamples)
        while pendingPCM.count >= fLen {
            let chunk = Array(pendingPCM[0..<fLen])
            pendingPCM.removeFirst(fLen)
            seq += 1
            let pkt = RemoteMicPacket.audio(sessionID: sessionID, seq: seq, sampleRate: sampleRate, pcm: chunk)
            let data = RemoteMicCodec.encode(pkt, key: key)
            if TunnelUDPSocket.send(sockFD, data: data, to: dst) {
                stats.packetsSent += 1
            }
        }
    }

    private func stopLocked(reason: RemoteMicByeReason, notifyPeer: Bool, nextState: RemoteMicRuntimeState, detail: String) {
        captureGeneration &+= 1
        if notifyPeer, sockFD >= 0, sessionID != 0, let key, let dst = destAddr {
            let bye = RemoteMicCodec.encode(.bye(sessionID: sessionID, reason: reason.rawValue), key: key)
            TunnelUDPSocket.send(sockFD, data: bye, to: dst)
            TunnelUDPSocket.send(sockFD, data: bye, to: dst)
        }
        if let engine = audioEngine {
            engine.inputNode.removeTap(onBus: 0)
            engine.stop()
            audioEngine = nil
        }
        timerSource?.cancel()
        timerSource = nil
        if let src = readSource {
            sockFD = -1
            readSource = nil
            src.cancel()
        } else if sockFD >= 0 {
            close(sockFD)
            sockFD = -1
        }
        standbyEnabled = false
        autoStartedSession = false
        sessionID = 0
        seq = 0
        pendingPCM.removeAll(keepingCapacity: false)
        stats.state = nextState
        stats.inputLevel = 0
        stats.standbyEnabled = false
        stats.detail = detail
        emitUpdate()
    }

    private func emitUpdate() {
        let snapshot = stats
        DispatchQueue.main.async { [weak self] in
            self?.onUpdate?(snapshot)
        }
    }
}

// MARK: - 受信側ランタイム (responder / 接続先)

public final class RemoteMicReceiver {
    public struct Stats: Equatable {
        public var state: RemoteMicRuntimeState = .idle
        public var outputLevel: Float = 0.0
        public var packetsReceived: UInt64 = 0
        public var packetsRejected: UInt64 = 0
        public var bufferedFrames: Int = 0
        public var underruns: UInt64 = 0
        public var externalInputActive: Bool = false
        public var peerStandbyConnected: Bool = false
        public var deviceName: String = ""
        public var detail: String = ""
    }

    public var onUpdate: ((Stats) -> Void)?

    private let queue = DispatchQueue(label: "com.lovyan03.lovyanvpn.remotemic.receiver")
    private var sockFD: Int32 = -1
    private var readSource: DispatchSourceRead?
    private var timerSource: DispatchSourceTimer?

    private var key: RemoteMicKey?
    private var outputDeviceID: AudioObjectID = kAudioObjectUnknown
    private var outputDeviceRate: Double = 48000.0
    private var ioProcID: AudioDeviceIOProcID?
    private var ifaceSummary: String = ""

    // 待機中の対向機 (initiator) 情報
    private var standbyPeerAddr: sockaddr_in?
    private var standbyClientNonce: UInt64 = 0
    private var lastStandbyAt: Double = 0

    // CoreAudio 外部入力クライアント監視 (100ms 周期)
    private var demandValid: Bool = false
    private var demandActive: Bool = false
    private var demandGen: UInt64 = 1
    private var demandFalseSince: Double? = nil
    private var lastAckSentAt: Double = 0

    // アクティブ音声セッション
    private var sessionID: UInt64 = 0
    private var activeClientNonce: UInt64 = 0
    private var peerAddr: sockaddr_in?
    private var packetSampleRate: UInt32 = RemoteMicConstants.defaultSampleRate
    private var replayWindow = MicReplayWindow()
    private var lastAcceptedSeq: UInt64 = 0
    private var lastAudioAt: Double = 0
    private var lastRxPeak: Float = 0

    // CoreAudio リアルタイムスレッドとの共有 (ヒープ確保 os_unfair_lock + 事前確保バッファ、RT 側でヒープ確保・ブロックしない)
    private let audioLock: UnsafeMutablePointer<os_unfair_lock_s>
    private var jitter = MicJitterBuffer(sampleRate: RemoteMicConstants.defaultSampleRate)
    private var rateRatio: Double = 0.5
    private var lastIOCallbackTicks: UInt64 = 0
    private var latestRMS: Float = 0
    private let scratchCapacity = 4096
    private let scratchMono: UnsafeMutablePointer<Float>

    private var stats = Stats()

    public init() {
        self.audioLock = UnsafeMutablePointer<os_unfair_lock_s>.allocate(capacity: 1)
        self.audioLock.initialize(to: os_unfair_lock_s())
        self.scratchMono = UnsafeMutablePointer<Float>.allocate(capacity: 4096)
        self.scratchMono.initialize(repeating: 0.0, count: 4096)
    }

    deinit {
        timerSource?.cancel()
        timerSource = nil
        if let pid = ioProcID, outputDeviceID != kAudioObjectUnknown {
            AudioDeviceStop(outputDeviceID, pid)
            AudioDeviceDestroyIOProcID(outputDeviceID, pid)
            ioProcID = nil
        }
        if let src = readSource {
            src.cancel()
            readSource = nil
            sockFD = -1
        } else if sockFD >= 0 {
            close(sockFD)
            sockFD = -1
        }
        scratchMono.deinitialize(count: scratchCapacity)
        scratchMono.deallocate()
        audioLock.deinitialize(count: 1)
        audioLock.deallocate()
    }

    public var isRunning: Bool {
        queue.sync {
            switch stats.state {
            case .standby, .connecting, .active: return true
            case .idle, .error: return false
            }
        }
    }

    public var isReceivingAudio: Bool {
        queue.sync { stats.state == .active }
    }

    /// 受信待機 (.standby) を開始する。音声セッションが始まるまで仮想デバイスへの AudioDeviceStart は行わない。
    public func start(
        deviceUID: String = RemoteMicConstants.defaultVirtualDeviceUID,
        port: UInt16 = RemoteMicConstants.defaultPort,
        key: RemoteMicKey
    ) {
        queue.async { [weak self] in
            guard let self else { return }
            self.stopLocked(reason: .userStop, notifyPeer: false, nextState: .idle, detail: "")

            guard let dev = RemoteMicAudioDevices.findDevice(uid: deviceUID), dev.isVirtual else {
                self.stats = Stats(state: .error("仮想マイク出力デバイスが見つかりません (\(deviceUID))。先にドライバを導入してください"))
                self.emitUpdate()
                return
            }
            let ifaces = discoverTunnelIPv4s()
            guard let iface = ifaces.first else {
                self.stats = Stats(state: .error("稼働中のトンネルインターフェース (feth) が見つかりません"))
                self.emitUpdate()
                return
            }

            let fd: Int32
            do {
                fd = try TunnelUDPSocket.makeBoundSocket(localIP: iface.ip, port: port, ifaceName: iface.name)
            } catch {
                self.stats = Stats(state: .error(error.localizedDescription))
                self.emitUpdate()
                return
            }

            self.sockFD = fd
            self.key = key
            self.outputDeviceID = dev.id
            self.outputDeviceRate = dev.sampleRate
            self.ifaceSummary = "\(iface.name) (\(iface.ip):\(port))"
            self.standbyPeerAddr = nil
            self.standbyClientNonce = 0
            self.lastStandbyAt = 0
            self.demandValid = false
            self.demandActive = false
            self.demandGen = 1
            self.demandFalseSince = nil
            self.lastAckSentAt = 0
            self.sessionID = 0
            self.activeClientNonce = 0
            self.peerAddr = nil
            self.replayWindow.reset()
            self.lastAcceptedSeq = 0
            self.lastAudioAt = 0

            let freshJitter = MicJitterBuffer(sampleRate: self.packetSampleRate)
            os_unfair_lock_lock(self.audioLock)
            self.jitter = freshJitter
            self.rateRatio = Double(self.packetSampleRate) / max(1.0, dev.sampleRate)
            self.lastIOCallbackTicks = mach_absolute_time()
            self.latestRMS = 0
            os_unfair_lock_unlock(self.audioLock)

            self.stats = Stats(
                state: .standby,
                deviceName: dev.name,
                detail: "\(self.ifaceSummary) で待機中 → \(dev.name)"
            )
            self.emitUpdate()

            self.setupSocketReadLocked(fd: fd)
            self.setupTimerLocked()
        }
    }

    public func stop(reason: RemoteMicByeReason = .userStop, notifyPeer: Bool = true, detail: String = "") {
        queue.async { [weak self] in
            self?.stopLocked(reason: reason, notifyPeer: notifyPeer, nextState: .idle, detail: detail)
        }
    }

    private func ensureAudioOutputStartedLocked() -> Bool {
        if ioProcID != nil { return true }
        guard outputDeviceID != kAudioObjectUnknown, RemoteMicAudioDevices.isDeviceAlive(outputDeviceID) else {
            return false
        }
        var procID: AudioDeviceIOProcID?
        let scratch = self.scratchMono
        let cap = self.scratchCapacity

        let st1 = AudioDeviceCreateIOProcIDWithBlock(&procID, outputDeviceID, nil) { [weak self] _, _, _, outOutputData, _ in
            guard let self else { return }
            let outList = UnsafeMutableAudioBufferListPointer(UnsafeMutablePointer(mutating: outOutputData))
            guard let firstBuf = outList.first, firstBuf.mData != nil, firstBuf.mNumberChannels > 0 else { return }
            let chCount = Int(firstBuf.mNumberChannels)
            let frames = min(cap, Int(firstBuf.mDataByteSize) / (MemoryLayout<Float>.size * chCount))
            guard frames > 0 else { return }

            var active = false
            if os_unfair_lock_trylock(self.audioLock) {
                self.lastIOCallbackTicks = mach_absolute_time()
                active = self.jitter.pop(count: frames, into: scratch, rateRatio: self.rateRatio)
                var sumSq: Float = 0
                if active {
                    for i in 0..<frames {
                        let s = scratch[i]
                        sumSq += s * s
                    }
                }
                self.latestRMS = sqrt(sumSq / Float(frames))
                os_unfair_lock_unlock(self.audioLock)
            } else {
                memset(scratch, 0, frames * MemoryLayout<Float>.size)
            }

            for buf in outList {
                guard let raw = buf.mData?.assumingMemoryBound(to: Float.self) else { continue }
                let bCh = Int(buf.mNumberChannels)
                let bFrames = Int(buf.mDataByteSize) / (MemoryLayout<Float>.size * max(1, bCh))
                let n = min(frames, bFrames)
                if bCh == 1 {
                    for i in 0..<n { raw[i] = scratch[i] }
                    if n < bFrames {
                        for i in n..<bFrames { raw[i] = 0.0 }
                    }
                } else {
                    for i in 0..<n {
                        let s = scratch[i]
                        for c in 0..<bCh {
                            raw[i * bCh + c] = s
                        }
                    }
                    if n < bFrames {
                        for i in n..<bFrames {
                            for c in 0..<bCh { raw[i * bCh + c] = 0.0 }
                        }
                    }
                }
            }
        }
        guard st1 == noErr, let pid = procID else {
            return false
        }

        // 受信側は出力ストリームのみ使用 (入力ストリーム無効化の成否を必ず検証し、失敗時は開始しない)
        var inUsageAddr = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyIOProcStreamUsage,
            mScope: kAudioObjectPropertyScopeInput,
            mElement: kAudioObjectPropertyElementMain
        )
        var usageSize: UInt32 = 0
        guard AudioObjectGetPropertyDataSize(outputDeviceID, &inUsageAddr, 0, nil, &usageSize) == noErr,
              usageSize >= UInt32(MemoryLayout<AudioHardwareIOProcStreamUsage>.size) else {
            AudioDeviceDestroyIOProcID(outputDeviceID, pid)
            return false
        }
        let rawUsage = UnsafeMutableRawPointer.allocate(byteCount: Int(usageSize), alignment: MemoryLayout<AudioHardwareIOProcStreamUsage>.alignment)
        defer { rawUsage.deallocate() }
        memset(rawUsage, 0, Int(usageSize))
        let usage = rawUsage.assumingMemoryBound(to: AudioHardwareIOProcStreamUsage.self)
        usage.pointee.mIOProc = unsafeBitCast(pid, to: UnsafeMutableRawPointer.self)
        guard AudioObjectGetPropertyData(outputDeviceID, &inUsageAddr, 0, nil, &usageSize, rawUsage) == noErr else {
            AudioDeviceDestroyIOProcID(outputDeviceID, pid)
            return false
        }
        let nStreams = Int(usage.pointee.mNumberStreams)
        if nStreams > 0 {
            guard let offset = MemoryLayout<AudioHardwareIOProcStreamUsage>.offset(of: \.mStreamIsOn) else {
                AudioDeviceDestroyIOProcID(outputDeviceID, pid)
                return false
            }
            let streamIsOnPtr = rawUsage.advanced(by: offset).assumingMemoryBound(to: UInt32.self)
            for i in 0..<nStreams { streamIsOnPtr[i] = 0 }
            guard AudioObjectSetPropertyData(outputDeviceID, &inUsageAddr, 0, nil, usageSize, rawUsage) == noErr else {
                AudioDeviceDestroyIOProcID(outputDeviceID, pid)
                return false
            }
        }

        os_unfair_lock_lock(audioLock)
        lastIOCallbackTicks = mach_absolute_time()
        latestRMS = 0
        os_unfair_lock_unlock(audioLock)

        let st2 = AudioDeviceStart(outputDeviceID, pid)
        guard st2 == noErr else {
            AudioDeviceDestroyIOProcID(outputDeviceID, pid)
            return false
        }
        self.ioProcID = pid
        return true
    }

    private func stopAudioOutputLocked() {
        if let pid = ioProcID, outputDeviceID != kAudioObjectUnknown {
            AudioDeviceStop(outputDeviceID, pid)
            AudioDeviceDestroyIOProcID(outputDeviceID, pid)
            ioProcID = nil
        }
        os_unfair_lock_lock(audioLock)
        jitter.reset()
        latestRMS = 0
        os_unfair_lock_unlock(audioLock)
    }

    private func setupSocketReadLocked(fd: Int32) {
        let src = DispatchSource.makeReadSource(fileDescriptor: fd, queue: queue)
        src.setEventHandler { [weak self] in
            self?.drainIncomingLocked()
        }
        src.setCancelHandler {
            close(fd)
        }
        src.resume()
        self.readSource = src
    }

    private func setupTimerLocked() {
        let t = DispatchSource.makeTimerSource(queue: queue)
        t.schedule(deadline: .now() + .milliseconds(100), repeating: .milliseconds(100))
        t.setEventHandler { [weak self] in
            self?.onTickLocked()
        }
        t.resume()
        self.timerSource = t
    }

    private func buildAckFlagsLocked() -> UInt32 {
        var f: UInt32 = 0
        if demandValid { f |= RemoteMicAckFlags.demandValid }
        if demandActive { f |= RemoteMicAckFlags.demandActive }
        return f
    }

    private func buildStandbyAckFlagsLocked(deviceReady: Bool, immediateDemandValid: Bool, immediateDemandActive: Bool) -> UInt32 {
        var f: UInt32 = 0
        if immediateDemandActive { f |= RemoteMicStandbyAckFlags.demandActive }
        if deviceReady { f |= RemoteMicStandbyAckFlags.deviceReady }
        if immediateDemandValid { f |= RemoteMicStandbyAckFlags.demandValid }
        return f
    }

    private func sendStandbyAckIfPossibleLocked(deviceReady: Bool, immediateDemandValid: Bool, immediateDemandActive: Bool) {
        guard sockFD >= 0, let key, let peer = standbyPeerAddr, standbyClientNonce != 0 else { return }
        let flags = buildStandbyAckFlagsLocked(deviceReady: deviceReady, immediateDemandValid: immediateDemandValid, immediateDemandActive: immediateDemandActive)
        let pkt = RemoteMicCodec.encode(.standbyAck(clientNonce: standbyClientNonce, demandGen: demandGen, flags: flags), key: key)
        TunnelUDPSocket.send(sockFD, data: pkt, to: peer)
    }

    private func onTickLocked() {
        guard stats.state == .standby || stats.state == .active else { return }
        let now = monotonicNow()

        if !RemoteMicAudioDevices.isDeviceAlive(outputDeviceID) {
            stopLocked(reason: .outputLost, notifyPeer: true, nextState: .error("仮想マイク出力デバイスが消失したため受信を停止しました"), detail: "")
            return
        }

        // 1. CoreAudio プロセス API で外部入力クライアントの稼働を同期再評価 (100ms 周期)
        let probe = RemoteMicAudioDevices.hasExternalInputClient(deviceID: outputDeviceID)
        var demandChanged = false
        if !probe.valid {
            if demandValid || demandActive {
                demandValid = false
                demandActive = false
                demandFalseSince = nil
                demandGen &+= 1
                demandChanged = true
            }
        } else {
            if !demandValid {
                demandValid = true
                demandGen &+= 1
            }
            if probe.active {
                demandFalseSince = nil
                if !demandActive {
                    demandActive = true
                    demandGen &+= 1
                    demandChanged = true
                }
            } else if demandActive {
                if let since = demandFalseSince {
                    if now - since >= RemoteMicConstants.demandStopDebounceSec {
                        demandActive = false
                        demandFalseSince = nil
                        demandGen &+= 1
                        demandChanged = true
                    }
                } else {
                    demandFalseSince = now
                }
            }
        }

        let peerStandbyAlive = (standbyPeerAddr != nil) && (now - lastStandbyAt <= RemoteMicConstants.standbyPeerTTLSec)
        stats.externalInputActive = demandActive
        stats.peerStandbyConnected = peerStandbyAlive

        // 需要が立ち上がったら待機中の送信側へ即時プッシュ (直前の実測 probe.valid && probe.active を使う)
        if demandChanged && demandActive && probe.valid && probe.active && sessionID == 0 && peerStandbyAlive {
            sendStandbyAckIfPossibleLocked(deviceReady: true, immediateDemandValid: true, immediateDemandActive: true)
        }

        // 2. アクティブセッション中の出力レート追従・ACK 送信・無音タイムアウト処理
        if sessionID != 0 {
            let currentRate = RemoteMicAudioDevices.getSampleRate(outputDeviceID)
            let nowTicks = mach_absolute_time()
            os_unfair_lock_lock(audioLock)
            if currentRate > 0 && currentRate != outputDeviceRate {
                outputDeviceRate = currentRate
                rateRatio = Double(packetSampleRate) / currentRate
            }
            let lastTicks = lastIOCallbackTicks
            stats.outputLevel = latestRMS
            stats.bufferedFrames = jitter.bufferedFrames
            stats.underruns = jitter.underruns
            os_unfair_lock_unlock(audioLock)

            let ioElapsed = nowTicks >= lastTicks ? machTicksToSeconds(nowTicks - lastTicks) : 0.0
            let ioAlive = (ioProcID != nil) && (ioElapsed <= RemoteMicConstants.rxActiveWindowSec)

            if lastAcceptedSeq > 0,
               (now - lastAudioAt) <= RemoteMicConstants.rxActiveWindowSec,
               ioAlive,
               let key,
               let peer = peerAddr {
                if demandChanged || (now - lastAckSentAt >= RemoteMicConstants.ackIntervalSec) {
                    let ack = RemoteMicCodec.encode(
                        .ack(sessionID: sessionID, ackSeq: lastAcceptedSeq, flags: buildAckFlagsLocked(), demandGen: demandGen),
                        key: key
                    )
                    TunnelUDPSocket.send(sockFD, data: ack, to: peer)
                    lastAckSentAt = now
                }
                stats.state = .active
                stats.detail = String(format: "受信中 (%dkHz → %@ | rx=%llu buf=%d und=%llu pk=%.2f)",
                                      packetSampleRate / 1000, stats.deviceName, stats.packetsReceived, stats.bufferedFrames, stats.underruns, lastRxPeak)
            } else if (now - lastAudioAt) > RemoteMicConstants.ackTimeoutSec {
                // 音声が途絶えたら仮想出力を止めて待機状態へ戻る
                sessionID = 0
                activeClientNonce = 0
                peerAddr = nil
                lastAcceptedSeq = 0
                stopAudioOutputLocked()
                stats.state = .standby
                stats.outputLevel = 0
                stats.bufferedFrames = 0
                stats.detail = standbyDetailText(peerStandbyAlive: peerStandbyAlive)
            }
        } else {
            stats.state = .standby
            stats.outputLevel = 0
            stats.bufferedFrames = 0
            stats.detail = standbyDetailText(peerStandbyAlive: peerStandbyAlive)
        }
        emitUpdate()
    }

    private func standbyDetailText(peerStandbyAlive: Bool) -> String {
        if demandActive {
            return peerStandbyAlive
                ? "マイク要求検知 → 送信側を起動中…"
                : "マイク要求中 (送信側が自動連動待機オフ)"
        }
        return peerStandbyAlive
            ? "待機中 (自動連動OK → \(stats.deviceName))"
            : "\(ifaceSummary) で待機中 → \(stats.deviceName)"
    }

    private func sameEndpoint(_ a: sockaddr_in?, _ b: sockaddr_in) -> Bool {
        guard let a else { return false }
        return a.sin_addr.s_addr == b.sin_addr.s_addr && a.sin_port == b.sin_port
    }

    private func drainIncomingLocked() {
        guard sockFD >= 0, let key else { return }
        var buf = [UInt8](repeating: 0, count: 2048)
        for _ in 0..<TunnelUDPSocket.maxDrainPacketsPerEvent {
            guard sockFD >= 0 else { break }
            var from = sockaddr_in()
            var fromLen = socklen_t(MemoryLayout<sockaddr_in>.size)
            let n = withUnsafeMutablePointer(to: &from) { ptr in
                ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sa in
                    recvfrom(sockFD, &buf, buf.count, 0, sa, &fromLen)
                }
            }
            if n <= 0 { break }
            let data = Data(buf[0..<n])
            guard let pkt = RemoteMicCodec.decode(data, key: key) else {
                stats.packetsRejected += 1
                continue
            }

            switch pkt {
            case .standby(let clientNonce, _, _):
                let now = monotonicNow()
                self.standbyPeerAddr = from
                self.standbyClientNonce = clientNonce
                self.lastStandbyAt = now
                let alive = RemoteMicAudioDevices.isDeviceAlive(outputDeviceID)
                // 新規開始判定には停止猶予中の保存値を使わず、その場で再評価した probe 結果のみを返す
                let probe: (valid: Bool, active: Bool) = alive
                    ? RemoteMicAudioDevices.hasExternalInputClient(deviceID: outputDeviceID)
                    : (valid: false, active: false)
                if probe.valid {
                    if !demandValid { demandValid = true; demandGen &+= 1 }
                    if probe.active && !demandActive {
                        demandActive = true
                        demandFalseSince = nil
                        demandGen &+= 1
                    }
                } else {
                    if demandValid || demandActive {
                        demandValid = false
                        demandActive = false
                        demandFalseSince = nil
                        demandGen &+= 1
                    }
                }
                sendStandbyAckIfPossibleLocked(
                    deviceReady: alive,
                    immediateDemandValid: probe.valid,
                    immediateDemandActive: probe.valid && probe.active
                )

            case .hello(let clientNonce, let sr, let fs, let autoStart):
                let now = monotonicNow()
                // 自動開始の HELLO (再送含む) は welcome 発行直前に最新の入力需要を再確認し、需要なしなら拒否する
                if autoStart {
                    let probe = RemoteMicAudioDevices.hasExternalInputClient(deviceID: outputDeviceID)
                    guard probe.valid && probe.active else {
                        stats.packetsRejected += 1
                        continue
                    }
                }
                if sessionID != 0 && sameEndpoint(peerAddr, from) && activeClientNonce == clientNonce && sr == packetSampleRate {
                    let welcome = RemoteMicCodec.encode(.welcome(clientNonce: clientNonce, serverNonce: sessionID, sampleRate: sr, frameSamples: fs), key: key)
                    TunnelUDPSocket.send(sockFD, data: welcome, to: from)
                    continue
                }
                if sessionID != 0 && lastAcceptedSeq > 0 && (now - lastAudioAt) <= RemoteMicConstants.rxActiveWindowSec {
                    stats.packetsRejected += 1
                    continue
                }
                guard ensureAudioOutputStartedLocked() else {
                    stats.packetsRejected += 1
                    continue
                }

                let sn = randomNonZeroUInt64()
                self.sessionID = sn
                self.activeClientNonce = clientNonce
                self.peerAddr = from
                self.packetSampleRate = sr
                self.replayWindow.reset()
                self.lastAcceptedSeq = 0
                self.lastAudioAt = now
                self.lastAckSentAt = 0

                let currentRate = RemoteMicAudioDevices.getSampleRate(outputDeviceID)
                self.outputDeviceRate = currentRate
                let newJitter = MicJitterBuffer(sampleRate: sr)
                let newRatio = Double(sr) / max(1.0, currentRate)
                os_unfair_lock_lock(self.audioLock)
                self.jitter = newJitter
                self.rateRatio = newRatio
                os_unfair_lock_unlock(self.audioLock)

                let welcome = RemoteMicCodec.encode(.welcome(clientNonce: clientNonce, serverNonce: sn, sampleRate: sr, frameSamples: fs), key: key)
                TunnelUDPSocket.send(sockFD, data: welcome, to: from)

            case .audio(let sid, let seq, let sr, let pcm):
                guard sid == sessionID, sr == packetSampleRate, sameEndpoint(peerAddr, from) else {
                    stats.packetsRejected += 1
                    continue
                }
                guard replayWindow.accept(seq) else {
                    stats.packetsRejected += 1
                    continue
                }
                self.lastAudioAt = monotonicNow()
                if seq > lastAcceptedSeq { lastAcceptedSeq = seq }
                stats.packetsReceived += 1

                var pk: Int32 = 0
                for s in pcm {
                    let a = abs(Int32(s))
                    if a > pk { pk = a }
                }
                self.lastRxPeak = Float(pk) / 32768.0

                os_unfair_lock_lock(self.audioLock)
                self.jitter.push(pcmInt16: pcm)
                os_unfair_lock_unlock(self.audioLock)

            case .bye(let sid, _):
                guard sid == sessionID else { continue }
                self.sessionID = 0
                self.activeClientNonce = 0
                self.peerAddr = nil
                self.lastAcceptedSeq = 0
                self.stopAudioOutputLocked()
                stats.state = .standby
                stats.outputLevel = 0
                stats.bufferedFrames = 0
                stats.detail = "送信側が停止しました (待機中 → \(stats.deviceName))"
                emitUpdate()

            case .welcome, .ack, .standbyAck:
                continue
            }
        }
    }

    private func stopLocked(reason: RemoteMicByeReason, notifyPeer: Bool, nextState: RemoteMicRuntimeState, detail: String) {
        if notifyPeer, sockFD >= 0, sessionID != 0, let key, let peer = peerAddr {
            let bye = RemoteMicCodec.encode(.bye(sessionID: sessionID, reason: reason.rawValue), key: key)
            TunnelUDPSocket.send(sockFD, data: bye, to: peer)
            TunnelUDPSocket.send(sockFD, data: bye, to: peer)
        }
        timerSource?.cancel()
        timerSource = nil
        stopAudioOutputLocked()
        if let src = readSource {
            sockFD = -1
            readSource = nil
            src.cancel()
        } else if sockFD >= 0 {
            close(sockFD)
            sockFD = -1
        }
        standbyPeerAddr = nil
        standbyClientNonce = 0
        lastStandbyAt = 0
        sessionID = 0
        activeClientNonce = 0
        peerAddr = nil
        lastAcceptedSeq = 0
        demandValid = false
        demandActive = false

        stats.state = nextState
        stats.outputLevel = 0
        stats.bufferedFrames = 0
        stats.externalInputActive = false
        stats.peerStandbyConnected = false
        if !detail.isEmpty { stats.detail = detail }
        emitUpdate()
    }

    private func emitUpdate() {
        let snapshot = stats
        DispatchQueue.main.async { [weak self] in
            self?.onUpdate?(snapshot)
        }
    }
}
