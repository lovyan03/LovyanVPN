import Foundation
import CryptoKit
import Security
import Darwin

// リモートマイク連携 (Core):
// LovyanVPN のトンネル内 IP (feth*) 限定で、接続元 (initiator) のマイク音声を
// 接続先 (responder) の仮想マイク (LovyanVPN Remote Mic) へ届けるための
// プロトコル・認証・リプレイ防止・ジッタ/時計ずれ補正・feth IP 解決。
//
// 画面 (Sources/App) や実音声ハードウェア I/O から独立しており、Tests/ で網羅検証できる。

public enum RemoteMicConstants {
    public static let defaultPort: UInt16 = 47810
    public static let magic: [UInt8] = [0x4C, 0x4D, 0x49, 0x43] // "LMIC"
    public static let protocolVersion: UInt8 = 1
    public static let macLength = 16
    public static let keyLength = 32
    public static let defaultSampleRate: UInt32 = 24000
    public static let supportedSampleRates: [UInt32] = [24000, 48000]
    public static let maxFrameSamples = 960
    public static let defaultVirtualDeviceUID = "com.lovyan03.lovyanvpn.mic.device"
    public static let defaultVirtualDeviceName = "LovyanVPN Remote Mic"

    public static let ackIntervalSec: Double = 0.25
    public static let ackTimeoutSec: Double = 1.5
    public static let handshakeTimeoutSec: Double = 2.0
    public static let rxActiveWindowSec: Double = 0.5
    public static let standbyIntervalSec: Double = 1.0
    public static let standbyPeerTTLSec: Double = 6.0
    public static let demandStopDebounceSec: Double = 0.6
    public static let hidIdleRejectSec: Double = 300.0       // 送信側の無操作 5 分超は新規自動起動を拒否
    public static let maxContinuousRecordSec: Double = 1800.0 // 連続録音上限 30 分

    /// MTU 1200 に 1 パケット (1002B + IP/UDP 28B = 1030B) で収まるフレーム長。
    /// 24kHz -> 480 samples (20ms, 960B PCM) / 48kHz -> 480 samples (10ms, 960B PCM)
    public static func frameSamples(for sampleRate: UInt32) -> UInt16 {
        return 480
    }
}

// MARK: - ペア別共有鍵 (32 バイト / 64 文字 hex)

public struct RemoteMicKey: Equatable {
    public let bytes: Data

    public init?(data: Data) {
        guard data.count == RemoteMicConstants.keyLength else { return nil }
        self.bytes = data
    }

    public init?(hex: String) {
        let trimmed = hex.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count == RemoteMicConstants.keyLength * 2 else { return nil }
        let ascii = Array(trimmed.utf8)
        guard ascii.count == RemoteMicConstants.keyLength * 2 else { return nil }
        func nibble(_ c: UInt8) -> UInt8? {
            switch c {
            case 48...57: return c - 48         // '0'-'9'
            case 65...70: return c - 65 + 10    // 'A'-'F'
            case 97...102: return c - 97 + 10   // 'a'-'f'
            default: return nil
            }
        }
        var out = Data(capacity: RemoteMicConstants.keyLength)
        var i = 0
        while i < ascii.count {
            guard let hi = nibble(ascii[i]), let lo = nibble(ascii[i + 1]) else { return nil }
            out.append((hi << 4) | lo)
            i += 2
        }
        self.bytes = out
    }

    public var hexString: String {
        bytes.map { String(format: "%02x", $0) }.joined()
    }

    public var symmetricKey: SymmetricKey {
        SymmetricKey(data: bytes)
    }

    public static func generate() -> RemoteMicKey {
        var raw = Data(count: RemoteMicConstants.keyLength)
        let rc = raw.withUnsafeMutableBytes { ptr in
            SecRandomCopyBytes(kSecRandomDefault, RemoteMicConstants.keyLength, ptr.baseAddress!)
        }
        if rc != errSecSuccess {
            // フォールバック (通常は起きない)
            for i in 0..<RemoteMicConstants.keyLength {
                raw[i] = UInt8.random(in: 0...255)
            }
        }
        return RemoteMicKey(data: raw)!
    }
}

/// ペア別共有鍵のファイル保存・読取・削除。
/// ad-hoc 署名アプリで macOS キーチェーンを使うと再ビルドのたびに確認ダイアログが出るため、
/// ログインユーザー専用の 0700 ディレクトリ配下に 0600 ファイルとして原子的に保存する。
public enum RemoteMicKeyStore {
    public static let defaultFileName = "remote-mic.key"

    public static func defaultDirectoryURL() -> URL {
        let base = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
            ?? URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent("Library/Application Support", isDirectory: true)
        return base.appendingPathComponent("LovyanVPN", isDirectory: true)
    }

    public static func keyFileURL(directory: URL? = nil) -> URL {
        (directory ?? defaultDirectoryURL()).appendingPathComponent(defaultFileName, isDirectory: false)
    }

    private static func validateDirectory(_ dirURL: URL, createIfMissing: Bool) -> Bool {
        let path = dirURL.path
        var st = stat()
        if lstat(path, &st) == 0 {
            // symlink を拒否し、自分所有のディレクトリであることのみ許可
            guard (st.st_mode & S_IFMT) == S_IFDIR, st.st_uid == getuid() else { return false }
            if (st.st_mode & 0o077) != 0 {
                guard chmod(path, 0o700) == 0 else { return false }
            }
            return true
        }
        guard createIfMissing else { return false }
        do {
            try FileManager.default.createDirectory(at: dirURL, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        } catch {
            return false
        }
        guard lstat(path, &st) == 0, (st.st_mode & S_IFMT) == S_IFDIR, st.st_uid == getuid() else { return false }
        return chmod(path, 0o700) == 0
    }

    public static func load(directory: URL? = nil) -> RemoteMicKey? {
        let dirURL = directory ?? defaultDirectoryURL()
        guard validateDirectory(dirURL, createIfMissing: false) else { return nil }
        let filePath = keyFileURL(directory: dirURL).path
        let fd = open(filePath, O_RDONLY | O_NOFOLLOW)
        guard fd >= 0 else { return nil }
        defer { close(fd) }

        var st = stat()
        guard fstat(fd, &st) == 0,
              (st.st_mode & S_IFMT) == S_IFREG,
              st.st_uid == getuid(),
              (st.st_mode & 0o077) == 0,
              st.st_size > 0, st.st_size <= 256 else {
            return nil
        }

        var buf = [UInt8](repeating: 0, count: Int(st.st_size))
        let n = read(fd, &buf, buf.count)
        guard n == buf.count, let str = String(bytes: buf, encoding: .utf8) else { return nil }
        return RemoteMicKey(hex: str)
    }

    @discardableResult
    public static func save(_ key: RemoteMicKey, directory: URL? = nil) -> Bool {
        let dirURL = directory ?? defaultDirectoryURL()
        guard validateDirectory(dirURL, createIfMissing: true) else { return false }
        let destURL = keyFileURL(directory: dirURL)
        var existing = stat()
        if lstat(destURL.path, &existing) == 0 {
            guard (existing.st_mode & S_IFMT) == S_IFREG, existing.st_uid == getuid() else { return false }
        }

        let tmpName = ".\(defaultFileName).tmp.\(UUID().uuidString)"
        let tmpPath = dirURL.appendingPathComponent(tmpName, isDirectory: false).path
        let fd = open(tmpPath, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600)
        guard fd >= 0 else { return false }

        let payload = Array((key.hexString + "\n").utf8)
        let written = payload.withUnsafeBytes { raw -> Int in
            guard let base = raw.baseAddress else { return -1 }
            return write(fd, base, payload.count)
        }
        let chmodOK = fchmod(fd, 0o600) == 0
        let syncOK = fsync(fd) == 0
        close(fd)

        guard written == payload.count, chmodOK, syncOK else {
            unlink(tmpPath)
            return false
        }
        guard rename(tmpPath, destURL.path) == 0 else {
            unlink(tmpPath)
            return false
        }
        return true
    }

    @discardableResult
    public static func delete(directory: URL? = nil) -> Bool {
        let filePath = keyFileURL(directory: directory).path
        let rc = unlink(filePath)
        return rc == 0 || errno == ENOENT
    }
}

// MARK: - ワイヤプロトコル (LMIC v1 + HMAC-SHA256 128bit)

public enum RemoteMicPacketType: UInt8 {
    case hello      = 0x01
    case welcome    = 0x02
    case audio      = 0x03
    case ack        = 0x04
    case bye        = 0x05
    case standby    = 0x06
    case standbyAck = 0x07
}

public enum RemoteMicByeReason: UInt32 {
    case userStop        = 1
    case outputLost      = 2
    case vpnDisconnected = 3
    case screenLocked    = 4
    case sleepOrWake     = 5
    case demandEnded     = 6
    case maxDuration     = 7
}

public enum RemoteMicAckFlags {
    public static let demandValid: UInt32  = 1 << 0
    public static let demandActive: UInt32 = 1 << 1
    public static let demandGenShift: UInt32 = 8
    public static let demandGenMask: UInt32  = 0x00FF_FFFF

    public static func pack(demandValid: Bool, demandActive: Bool, demandGen: UInt64) -> UInt32 {
        var f: UInt32 = 0
        if demandValid { f |= self.demandValid }
        if demandActive { f |= self.demandActive }
        let gen24 = UInt32(demandGen & UInt64(demandGenMask))
        f |= (gen24 << demandGenShift)
        return f
    }

    public static func unpackDemandGen(from flags: UInt32) -> UInt64 {
        UInt64((flags >> demandGenShift) & demandGenMask)
    }
}

public enum RemoteMicStandbyCaps {
    public static let autoStart: UInt32 = 1 << 0
    public static let autoStop: UInt32  = 1 << 1
}

public enum RemoteMicStandbyAckFlags {
    public static let demandActive: UInt32 = 1 << 0
    public static let deviceReady: UInt32  = 1 << 1
    public static let demandValid: UInt32  = 1 << 2
}

public enum RemoteMicPacket: Equatable {
    case hello(clientNonce: UInt64, sampleRate: UInt32, frameSamples: UInt16, autoStart: Bool = false)
    case welcome(clientNonce: UInt64, serverNonce: UInt64, sampleRate: UInt32, frameSamples: UInt16)
    case audio(sessionID: UInt64, seq: UInt64, sampleRate: UInt32, pcm: [Int16])
    case ack(sessionID: UInt64, ackSeq: UInt64, flags: UInt32, demandGen: UInt64 = 0)
    case bye(sessionID: UInt64, reason: UInt32)
    case standby(clientNonce: UInt64, capabilities: UInt32, lastDemandGen: UInt64)
    case standbyAck(clientNonce: UInt64, demandGen: UInt64, flags: UInt32)
}

public enum RemoteMicCodec {
    private static func appendU16BE(_ d: inout Data, _ v: UInt16) {
        d.append(UInt8((v >> 8) & 0xFF))
        d.append(UInt8(v & 0xFF))
    }
    private static func appendU32BE(_ d: inout Data, _ v: UInt32) {
        d.append(UInt8((v >> 24) & 0xFF))
        d.append(UInt8((v >> 16) & 0xFF))
        d.append(UInt8((v >> 8) & 0xFF))
        d.append(UInt8(v & 0xFF))
    }
    private static func appendU64BE(_ d: inout Data, _ v: UInt64) {
        appendU32BE(&d, UInt32((v >> 32) & 0xFFFF_FFFF))
        appendU32BE(&d, UInt32(v & 0xFFFF_FFFF))
    }
    private static func readU16BE(_ b: Data, at off: Int) -> UInt16 {
        (UInt16(b[off]) << 8) | UInt16(b[off + 1])
    }
    private static func readU32BE(_ b: Data, at off: Int) -> UInt32 {
        (UInt32(b[off]) << 24) | (UInt32(b[off + 1]) << 16) | (UInt32(b[off + 2]) << 8) | UInt32(b[off + 3])
    }
    private static func readU64BE(_ b: Data, at off: Int) -> UInt64 {
        (UInt64(readU32BE(b, at: off)) << 32) | UInt64(readU32BE(b, at: off + 4))
    }

    private static func computeMAC(_ body: Data, key: RemoteMicKey) -> Data {
        let full = HMAC<SHA256>.authenticationCode(for: body, using: key.symmetricKey)
        return Data(full).prefix(RemoteMicConstants.macLength)
    }

    private static func constantTimeEqual(_ a: Data, _ b: Data) -> Bool {
        guard a.count == b.count else { return false }
        var diff: UInt8 = 0
        for i in 0..<a.count {
            diff |= a[a.startIndex + i] ^ b[b.startIndex + i]
        }
        return diff == 0
    }

    public static func encode(_ packet: RemoteMicPacket, key: RemoteMicKey) -> Data {
        var body = Data()
        body.append(contentsOf: RemoteMicConstants.magic)
        body.append(RemoteMicConstants.protocolVersion)
        switch packet {
        case .hello(let clientNonce, let sampleRate, let frameSamples, let autoStart):
            body.append(RemoteMicPacketType.hello.rawValue)
            appendU64BE(&body, clientNonce)
            appendU32BE(&body, sampleRate)
            appendU16BE(&body, frameSamples)
            if autoStart {
                body.append(0x01)
            }
        case .welcome(let clientNonce, let serverNonce, let sampleRate, let frameSamples):
            body.append(RemoteMicPacketType.welcome.rawValue)
            appendU64BE(&body, clientNonce)
            appendU64BE(&body, serverNonce)
            appendU32BE(&body, sampleRate)
            appendU16BE(&body, frameSamples)
        case .audio(let sessionID, let seq, let sampleRate, let pcm):
            body.append(RemoteMicPacketType.audio.rawValue)
            appendU64BE(&body, sessionID)
            appendU64BE(&body, seq)
            appendU32BE(&body, sampleRate)
            body.reserveCapacity(body.count + pcm.count * 2 + RemoteMicConstants.macLength)
            for s in pcm {
                let u = UInt16(bitPattern: s)
                body.append(UInt8(u & 0xFF))        // Int16 little-endian
                body.append(UInt8((u >> 8) & 0xFF))
            }
        case .ack(let sessionID, let ackSeq, let flags, let demandGen):
            body.append(RemoteMicPacketType.ack.rawValue)
            appendU64BE(&body, sessionID)
            appendU64BE(&body, ackSeq)
            // 旧送信側 (payloadLen == 20 固定) との完全互換を保つため、demandGen は flags の上位 24bit へ格納する
            let packedFlags: UInt32
            if demandGen != 0 {
                packedFlags = (flags & 0xFF) | (UInt32(demandGen & UInt64(RemoteMicAckFlags.demandGenMask)) << RemoteMicAckFlags.demandGenShift)
            } else {
                packedFlags = flags
            }
            appendU32BE(&body, packedFlags)
        case .bye(let sessionID, let reason):
            body.append(RemoteMicPacketType.bye.rawValue)
            appendU64BE(&body, sessionID)
            appendU32BE(&body, reason)
        case .standby(let clientNonce, let capabilities, let lastDemandGen):
            body.append(RemoteMicPacketType.standby.rawValue)
            appendU64BE(&body, clientNonce)
            appendU32BE(&body, capabilities)
            appendU64BE(&body, lastDemandGen)
        case .standbyAck(let clientNonce, let demandGen, let flags):
            body.append(RemoteMicPacketType.standbyAck.rawValue)
            appendU64BE(&body, clientNonce)
            appendU64BE(&body, demandGen)
            appendU32BE(&body, flags)
        }
        let mac = computeMAC(body, key: key)
        body.append(mac)
        return body
    }

    public static func decode(_ data: Data, key: RemoteMicKey) -> RemoteMicPacket? {
        let minLen = 6 + RemoteMicConstants.macLength
        guard data.count >= minLen else { return nil }
        // 正規化した 0 始まりの Data として扱う
        let buf = Data(data)
        guard buf[0] == RemoteMicConstants.magic[0],
              buf[1] == RemoteMicConstants.magic[1],
              buf[2] == RemoteMicConstants.magic[2],
              buf[3] == RemoteMicConstants.magic[3],
              buf[4] == RemoteMicConstants.protocolVersion else {
            return nil
        }
        let bodyEnd = buf.count - RemoteMicConstants.macLength
        let body = buf.subdata(in: 0..<bodyEnd)
        let receivedMAC = buf.subdata(in: bodyEnd..<buf.count)
        let expectedMAC = computeMAC(body, key: key)
        guard constantTimeEqual(receivedMAC, expectedMAC) else { return nil }

        guard let type = RemoteMicPacketType(rawValue: buf[5]) else { return nil }
        let payloadLen = bodyEnd - 6

        switch type {
        case .hello:
            guard payloadLen == 14 || payloadLen == 15 else { return nil }
            let cn = readU64BE(buf, at: 6)
            let sr = readU32BE(buf, at: 14)
            let fs = readU16BE(buf, at: 18)
            var autoStart = false
            if payloadLen == 15 {
                guard buf[20] == 0x01 else { return nil }
                autoStart = true
            }
            guard RemoteMicConstants.supportedSampleRates.contains(sr),
                  fs > 0, Int(fs) <= RemoteMicConstants.maxFrameSamples else { return nil }
            return .hello(clientNonce: cn, sampleRate: sr, frameSamples: fs, autoStart: autoStart)

        case .welcome:
            guard payloadLen == 22 else { return nil }
            let cn = readU64BE(buf, at: 6)
            let sn = readU64BE(buf, at: 14)
            let sr = readU32BE(buf, at: 22)
            let fs = readU16BE(buf, at: 26)
            guard sn != 0,
                  RemoteMicConstants.supportedSampleRates.contains(sr),
                  fs > 0, Int(fs) <= RemoteMicConstants.maxFrameSamples else { return nil }
            return .welcome(clientNonce: cn, serverNonce: sn, sampleRate: sr, frameSamples: fs)

        case .audio:
            guard payloadLen >= 20 else { return nil }
            let pcmBytes = payloadLen - 20
            guard pcmBytes > 0, pcmBytes % 2 == 0 else { return nil }
            let sampleCount = pcmBytes / 2
            guard sampleCount <= RemoteMicConstants.maxFrameSamples else { return nil }
            let sid = readU64BE(buf, at: 6)
            let seq = readU64BE(buf, at: 14)
            let sr = readU32BE(buf, at: 22)
            guard sid != 0, seq != 0, RemoteMicConstants.supportedSampleRates.contains(sr) else { return nil }
            var pcm = [Int16](repeating: 0, count: sampleCount)
            var off = 26
            for i in 0..<sampleCount {
                let u = UInt16(buf[off]) | (UInt16(buf[off + 1]) << 8)
                pcm[i] = Int16(bitPattern: u)
                off += 2
            }
            return .audio(sessionID: sid, seq: seq, sampleRate: sr, pcm: pcm)

        case .ack:
            guard payloadLen == 20 else { return nil }
            let sid = readU64BE(buf, at: 6)
            let ackSeq = readU64BE(buf, at: 14)
            let rawFlags = readU32BE(buf, at: 22)
            let demandGen = RemoteMicAckFlags.unpackDemandGen(from: rawFlags)
            guard sid != 0 else { return nil }
            return .ack(sessionID: sid, ackSeq: ackSeq, flags: rawFlags & 0xFF, demandGen: demandGen)

        case .bye:
            guard payloadLen == 12 else { return nil }
            let sid = readU64BE(buf, at: 6)
            let reason = readU32BE(buf, at: 14)
            guard sid != 0 else { return nil }
            return .bye(sessionID: sid, reason: reason)

        case .standby:
            guard payloadLen == 20 else { return nil }
            let cn = readU64BE(buf, at: 6)
            let caps = readU32BE(buf, at: 14)
            let gen = readU64BE(buf, at: 18)
            guard cn != 0 else { return nil }
            return .standby(clientNonce: cn, capabilities: caps, lastDemandGen: gen)

        case .standbyAck:
            guard payloadLen == 20 else { return nil }
            let cn = readU64BE(buf, at: 6)
            let gen = readU64BE(buf, at: 14)
            let flags = readU32BE(buf, at: 22)
            guard cn != 0 else { return nil }
            return .standbyAck(clientNonce: cn, demandGen: gen, flags: flags)
        }
    }
}

// MARK: - リプレイ防止ウィンドウ (64 パケット)

public struct MicReplayWindow {
    public private(set) var maxSeq: UInt64 = 0
    private var bitmap: UInt64 = 0

    public init() {}

    public mutating func reset() {
        maxSeq = 0
        bitmap = 0
    }

    /// 新しい seq を受理できるならウィンドウを更新して true を返す。重複・古すぎる seq・0 は false。
    public mutating func accept(_ seq: UInt64) -> Bool {
        guard seq > 0 else { return false }
        if maxSeq == 0 {
            maxSeq = seq
            bitmap = 1
            return true
        }
        if seq > maxSeq {
            let diff = seq - maxSeq
            if diff >= 64 {
                bitmap = 1
            } else {
                bitmap = (bitmap << diff) | 1
            }
            maxSeq = seq
            return true
        }
        let diff = maxSeq - seq
        if diff >= 64 {
            return false
        }
        let mask: UInt64 = 1 << diff
        if (bitmap & mask) != 0 {
            return false
        }
        bitmap |= mask
        return true
    }
}

/// 送信側の ACK 検証: 古い ack_seq や未送信の ack_seq で生存期限を延ばさない。
public struct MicAckTracker {
    public private(set) var highestAckSeq: UInt64 = 0

    public init() {}

    public mutating func reset() {
        highestAckSeq = 0
    }

    /// 厳格に前進した ackSeq (highestAckSeq より大きく、lastSentSeq 以下) のみ受理して生存期限を更新する。
    public mutating func accept(ackSeq: UInt64, lastSentSeq: UInt64) -> Bool {
        guard ackSeq > 0, ackSeq <= lastSentSeq else { return false }
        guard ackSeq > highestAckSeq else { return false }
        highestAckSeq = ackSeq
        return true
    }
}

/// 録音中の需要状態トラッカー (フェイルクローズ設計)。
/// - ackSeq の進行とは独立に demandGen を追跡し、同一 ackSeq でも需要終了を即座に受理する。
/// - 同一世代での状態矛盾や監視無効化 (demandValid == false) は安全側 (停止) へ倒す。
public enum MicDemandDecision: Equatable {
    case keepRunning
    case stopNow(reason: String)
}

public struct MicDemandTracker {
    public private(set) var highestGen: UInt64 = 0
    public private(set) var lastActiveAtHighestGen: Bool? = nil
    public private(set) var hasObservedDemandActive: Bool = false
    public let autoStarted: Bool
    public let autoStopEnabled: Bool

    public init(autoStarted: Bool, autoStopEnabled: Bool = true) {
        self.autoStarted = autoStarted
        self.autoStopEnabled = autoStopEnabled
    }

    public mutating func observe(demandValid: Bool, demandActive: Bool, demandGen: UInt64) -> MicDemandDecision {
        guard autoStopEnabled || autoStarted else { return .keepRunning }
        guard demandValid else {
            return autoStarted
                ? .stopNow(reason: "受信側の入力監視が無効になったため録音を停止しました")
                : .keepRunning
        }
        if demandGen < highestGen {
            return .keepRunning
        }
        if demandGen == highestGen, let prev = lastActiveAtHighestGen, prev != demandActive {
            return .stopNow(reason: "受信側の需要状態が矛盾したため安全のため録音を停止しました")
        }
        highestGen = demandGen
        lastActiveAtHighestGen = demandActive
        if demandActive {
            hasObservedDemandActive = true
            return .keepRunning
        }
        if autoStarted || hasObservedDemandActive {
            return .stopNow(reason: "接続先のマイク使用が終了したため録音を自動停止しました")
        }
        return .keepRunning
    }
}

// MARK: - ジッタバッファ & 時計ずれ (ドリフト) 補正

/// 受信側ユーザー空間リングバッファ。
/// 送信側と受信側の水晶発振子差 (20〜100ppm) による長期的なバッファ枯渇・溢れを防ぐため、
/// 水位に応じて微小リサンプリング (±0.2%) を行う。アンダーラン時は必ず無音を出力する。
public final class MicJitterBuffer {
    private let capacity: Int
    private let targetFrames: Int
    private let lowWatermark: Int
    private let highWatermark: Int

    private var ring: [Float]
    private var readIndex: Int = 0
    private var writeIndex: Int = 0
    private var available: Int = 0
    private var fracPos: Double = 0.0
    private var primed: Bool = false

    public private(set) var underruns: UInt64 = 0
    public private(set) var overruns: UInt64 = 0
    public private(set) var driftCorrections: UInt64 = 0

    public init(sampleRate: UInt32) {
        // 目標水位 60ms、低水位 35ms (1 パケット 20ms より大きく取り、枯渇前に必ず補正へ入れる)、高水位 90ms、最大容量 240ms
        let sr = max(Int(sampleRate), 8000)
        self.targetFrames = (sr * 60) / 1000
        self.lowWatermark = (sr * 35) / 1000
        self.highWatermark = (sr * 90) / 1000
        self.capacity = (sr * 240) / 1000
        self.ring = [Float](repeating: 0, count: self.capacity)
    }

    public var bufferedFrames: Int { available }

    public func reset() {
        readIndex = 0
        writeIndex = 0
        available = 0
        fracPos = 0.0
        primed = false
    }

    public func push(pcmInt16: [Int16]) {
        guard !pcmInt16.isEmpty else { return }
        let scale: Float = 1.0 / 32768.0
        for s in pcmInt16 {
            if available == capacity {
                // 最も古い 1 サンプルを捨てて最新を優先
                readIndex = (readIndex + 1) % capacity
                available -= 1
                overruns += 1
            }
            ring[writeIndex] = Float(s) * scale
            writeIndex = (writeIndex + 1) % capacity
            available += 1
        }
        if !primed && available >= targetFrames {
            primed = true
        }
    }

    /// out に count フレームを書き出す。有効な音声を出せたら true、無音 (アンダーラン/未プライミング) なら false。
    /// rateRatio は (入力サンプルレート / 出力デバイスサンプルレート)。例: 24kHz 入力を 48kHz 出力へ出す場合は 0.5。
    @discardableResult
    public func pop(count: Int, into out: UnsafeMutablePointer<Float>, rateRatio: Double = 1.0) -> Bool {
        guard count > 0, rateRatio > 0 else { return false }
        if !primed || available < 2 {
            for i in 0..<count { out[i] = 0.0 }
            if primed {
                underruns += 1
                primed = false
                fracPos = 0.0
            }
            return false
        }

        // 水位に応じた微小レート補正 (±0.2% = ±2000ppm、100ppm の水晶差を十分吸収)
        let driftFactor: Double
        if available > highWatermark {
            driftFactor = 1.002
            driftCorrections += 1
        } else if available < lowWatermark {
            driftFactor = 0.998
            driftCorrections += 1
        } else {
            driftFactor = 1.0
        }
        let step = rateRatio * driftFactor

        var produced = 0
        while produced < count {
            let intStep = Int(fracPos)
            if intStep > 0 {
                let advance = min(intStep, available)
                readIndex = (readIndex + advance) % capacity
                available -= advance
                fracPos -= Double(advance)
            }
            if available < 2 {
                // 途中で枯渇した場合は残りを無音埋めし、再プライミングへ
                for i in produced..<count { out[i] = 0.0 }
                underruns += 1
                primed = false
                fracPos = 0.0
                return produced > 0
            }
            let s0 = ring[readIndex]
            let s1 = ring[(readIndex + 1) % capacity]
            let frac = Float(fracPos)
            out[produced] = s0 + (s1 - s0) * frac
            produced += 1
            fracPos += step
        }
        // 残りの整数分を進めておく
        let tailInt = Int(fracPos)
        if tailInt > 0 {
            let advance = min(tailInt, available)
            readIndex = (readIndex + advance) % capacity
            available -= advance
            fracPos -= Double(advance)
        }
        return true
    }
}

// MARK: - トンネル内 IP (feth*) 検出・検証

public struct TunnelInterfaceIPv4: Equatable {
    public let name: String
    public let ip: String
    public let netmask: String
    public let ipRaw: UInt32      // host byte order
    public let maskRaw: UInt32    // host byte order

    public init(name: String, ip: String, netmask: String, ipRaw: UInt32, maskRaw: UInt32) {
        self.name = name
        self.ip = ip
        self.netmask = netmask
        self.ipRaw = ipRaw
        self.maskRaw = maskRaw
    }

    /// 同一サブネット内の .1 アドレス (例: 10.99.1.2/24 -> 10.99.1.1) を推定する。
    public var defaultResponderIP: String? {
        guard maskRaw != 0, maskRaw != 0xFFFF_FFFF else { return nil }
        let network = ipRaw & maskRaw
        let candidate = network | 1
        guard candidate != ipRaw else { return nil }
        return Self.formatIPv4(candidate)
    }

    public func contains(ip targetIP: String) -> Bool {
        guard let target = Self.parseIPv4(targetIP) else { return false }
        return (target & maskRaw) == (ipRaw & maskRaw)
    }

    public static func parseIPv4(_ s: String) -> UInt32? {
        var addr = in_addr()
        guard s.withCString({ inet_pton(AF_INET, $0, &addr) }) == 1 else { return nil }
        return UInt32(bigEndian: addr.s_addr)
    }

    public static func formatIPv4(_ hostOrder: UInt32) -> String {
        var addr = in_addr(s_addr: hostOrder.bigEndian)
        var buf = [CChar](repeating: 0, count: Int(INET_ADDRSTRLEN))
        guard inet_ntop(AF_INET, &addr, &buf, socklen_t(INET_ADDRSTRLEN)) != nil else { return "" }
        return String(cString: buf)
    }
}

/// 稼働中の feth* インターフェースの IPv4 アドレス一覧を取得する。
public func discoverTunnelIPv4s() -> [TunnelInterfaceIPv4] {
    var ifap: UnsafeMutablePointer<ifaddrs>?
    guard getifaddrs(&ifap) == 0, let first = ifap else { return [] }
    defer { freeifaddrs(ifap) }

    var results: [TunnelInterfaceIPv4] = []
    var cur: UnsafeMutablePointer<ifaddrs>? = first
    while let node = cur {
        defer { cur = node.pointee.ifa_next }
        let flags = Int32(node.pointee.ifa_flags)
        guard (flags & IFF_UP) != 0 else { continue }
        guard let namePtr = node.pointee.ifa_name else { continue }
        let name = String(cString: namePtr)
        guard name.hasPrefix("feth") else { continue }
        guard let sa = node.pointee.ifa_addr, sa.pointee.sa_family == UInt8(AF_INET) else { continue }
        guard let nm = node.pointee.ifa_netmask, nm.pointee.sa_family == UInt8(AF_INET) else { continue }

        let sin = sa.withMemoryRebound(to: sockaddr_in.self, capacity: 1) { $0.pointee }
        let maskSin = nm.withMemoryRebound(to: sockaddr_in.self, capacity: 1) { $0.pointee }
        let ipRaw = UInt32(bigEndian: sin.sin_addr.s_addr)
        let maskRaw = UInt32(bigEndian: maskSin.sin_addr.s_addr)
        let ipStr = TunnelInterfaceIPv4.formatIPv4(ipRaw)
        let maskStr = TunnelInterfaceIPv4.formatIPv4(maskRaw)
        if !ipStr.isEmpty {
            results.append(TunnelInterfaceIPv4(name: name, ip: ipStr, netmask: maskStr, ipRaw: ipRaw, maskRaw: maskRaw))
        }
    }
    return results.sorted { $0.name < $1.name }
}

// MARK: - VPN 状態との連動ガード

/// 公開状態の評価から、リモートマイクの送受信を許可してよいか判定する。
public func remoteMicAllowedByVPN(_ evaluation: Evaluation) -> Bool {
    return evaluation.health == .connected
}
