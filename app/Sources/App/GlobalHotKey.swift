import Foundation
import Carbon

/// Carbon RegisterEventHotKey によるグローバルショートカット管理 (アクセシビリティ権限不要)。
/// - ⌃⌥M: リモートマイク送信の開始 / 停止トグル
/// - ⌃⌥⇧M: 送信中のミュート切替
final class GlobalHotKeyManager {
    private static let signature: OSType = 0x4C564D43 // 'LVMC'
    private static let idToggleSend: UInt32 = 1
    private static let idToggleMute: UInt32 = 2

    private var eventHandlerRef: EventHandlerRef?
    private var toggleSendRef: EventHotKeyRef?
    private var toggleMuteRef: EventHotKeyRef?
    private var registered = false

    var onToggleSend: (() -> Void)?
    var onToggleMute: (() -> Void)?

    deinit {
        unregister()
    }

    func register() {
        guard !registered else { return }
        var eventSpec = EventTypeSpec(
            eventClass: OSType(kEventClassKeyboard),
            eventKind: UInt32(kEventHotKeyPressed)
        )
        let selfPtr = Unmanaged.passUnretained(self).toOpaque()
        let installStatus = InstallEventHandler(
            GetApplicationEventTarget(),
            { _, eventRef, userData -> OSStatus in
                guard let eventRef, let userData else { return noErr }
                var hkID = EventHotKeyID()
                let err = GetEventParameter(
                    eventRef,
                    EventParamName(kEventParamDirectObject),
                    EventParamType(typeEventHotKeyID),
                    nil,
                    MemoryLayout<EventHotKeyID>.size,
                    nil,
                    &hkID
                )
                guard err == noErr, hkID.signature == GlobalHotKeyManager.signature else { return noErr }
                let mgr = Unmanaged<GlobalHotKeyManager>.fromOpaque(userData).takeUnretainedValue()
                DispatchQueue.main.async {
                    if hkID.id == GlobalHotKeyManager.idToggleSend {
                        mgr.onToggleSend?()
                    } else if hkID.id == GlobalHotKeyManager.idToggleMute {
                        mgr.onToggleMute?()
                    }
                }
                return noErr
            },
            1,
            &eventSpec,
            selfPtr,
            &eventHandlerRef
        )
        guard installStatus == noErr else { return }

        let keyCodeM = UInt32(kVK_ANSI_M)
        let toggleID = EventHotKeyID(signature: Self.signature, id: Self.idToggleSend)
        var sendRef: EventHotKeyRef?
        let rcSend = RegisterEventHotKey(
            keyCodeM,
            UInt32(controlKey | optionKey),
            toggleID,
            GetApplicationEventTarget(),
            0,
            &sendRef
        )
        if rcSend == noErr { toggleSendRef = sendRef }

        let muteID = EventHotKeyID(signature: Self.signature, id: Self.idToggleMute)
        var muteRef: EventHotKeyRef?
        let rcMute = RegisterEventHotKey(
            keyCodeM,
            UInt32(controlKey | optionKey | shiftKey),
            muteID,
            GetApplicationEventTarget(),
            0,
            &muteRef
        )
        if rcMute == noErr { toggleMuteRef = muteRef }

        if toggleSendRef == nil && toggleMuteRef == nil {
            if let h = eventHandlerRef {
                RemoveEventHandler(h)
                eventHandlerRef = nil
            }
            registered = false
        } else {
            registered = true
        }
    }

    func unregister() {
        if let ref = toggleSendRef {
            UnregisterEventHotKey(ref)
            toggleSendRef = nil
        }
        if let ref = toggleMuteRef {
            UnregisterEventHotKey(ref)
            toggleMuteRef = nil
        }
        if let h = eventHandlerRef {
            RemoveEventHandler(h)
            eventHandlerRef = nil
        }
        registered = false
    }
}
