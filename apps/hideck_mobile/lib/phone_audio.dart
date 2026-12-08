import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

enum CallAudioOutput {
  earpiece('earpiece', '听筒'),
  speaker('speaker', '免提'),
  bluetooth('bluetooth', '蓝牙耳机'),
  wired('wired-headset', '有线耳机');

  const CallAudioOutput(this.id, this.label);

  final String id;
  final String label;

  static CallAudioOutput? byId(Object? id) =>
      values.where((output) => output.id == id).firstOrNull;
}

typedef CallAudioState = ({
  List<CallAudioOutput> available,
  CallAudioOutput? current,
});

abstract final class PhoneAudio {
  static const _channel = MethodChannel('hideck/phone-audio');

  static bool get supported => defaultTargetPlatform == TargetPlatform.android;

  // The native layer owns routing on Android 12 and later. Older Android
  // versions keep WebRTC's audio manager and expose its device choices.
  static Future<bool> beginCall() async =>
      supported && (await _channel.invokeMethod<bool>('beginCall') ?? false);

  static Future<void> endCall() async {
    if (supported) await _channel.invokeMethod<void>('endCall');
  }

  static Future<({CallAudioState state, bool managed})> callOutputs() async {
    final value = (await _channel.invokeMapMethod<String, Object?>('outputs'))!;
    return (
      state: (
        available: ((value['available'] as List?) ?? const [])
            .map(CallAudioOutput.byId)
            .whereType<CallAudioOutput>()
            .toList(),
        current: CallAudioOutput.byId(value['current']),
      ),
      managed: value['managed'] == true,
    );
  }

  static Future<bool> selectOutput(CallAudioOutput output) async =>
      await _channel.invokeMethod<bool>('selectOutput', output.id) ?? false;

  static Future<String> ringtoneTitle() async =>
      await _channel.invokeMethod<String>('ringtoneTitle') ?? '系统默认铃声';

  static Future<String?> chooseRingtone() =>
      _channel.invokeMethod<String>('chooseRingtone');

  static Future<void> ring() => _setRinging('ring');

  static Future<void> stopRinging() => _setRinging('stopRinging');

  static Future<void> _setRinging(String method) async {
    if (!supported) return;
    try {
      await _channel.invokeMethod<void>(method);
    } on MissingPluginException {
      // Flutter widget tests do not start the Android activity.
    } on PlatformException catch (error) {
      debugPrint('Incoming ringtone unavailable (${error.code})');
    }
  }
}
