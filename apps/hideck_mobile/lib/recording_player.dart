import 'dart:async';
import 'dart:io';

// Keep the same Material API as the rest of the Android app.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:path_provider/path_provider.dart';

import 'api.dart';
import 'call_screen.dart' show phoneControlSurface;
import 'dial_controller.dart';

class RecordingPlayer extends StatefulWidget {
  const RecordingPlayer({super.key, required this.api, required this.record});

  final HideckApi api;
  final PhoneCall record;

  @override
  State<RecordingPlayer> createState() => _RecordingPlayerState();
}

class _RecordingPlayerState extends State<RecordingPlayer>
    with AutomaticKeepAliveClientMixin {
  @override
  bool get wantKeepAlive => true;

  static const _channel = MethodChannel('hideck/recording');
  late Future<void> _load;
  late Completer<void> _cancel;
  File? _file;
  Timer? _poll;
  bool _loading = true;
  int _lastUpdate = 0;
  bool _playing = false;
  int _duration = 0;
  int _position = 0;
  double? _seekPosition;
  String? _error;

  @override
  void initState() {
    super.initState();
    _startLoading();
  }

  void _startLoading() {
    _cancel = Completer<void>();
    _load = _prepare();
  }

  Future<void> _prepare() async {
    try {
      final cache = await getTemporaryDirectory();
      if (!mounted) return;
      final directory = await cache.createTemp('hideck-call-');
      final file = File('${directory.path}/recording.mp3');
      _file = file;
      if (!mounted) return;
      await widget.api.downloadRecording(
        widget.record.recordingName,
        file,
        canceled: _cancel.future,
      );
      if (!mounted) return;
      await _channel.invokeMethod<void>('open', {'path': file.path});
      if (!mounted) return;
      await _update('play');
      if (!mounted || _error != null) return;
      _poll = Timer.periodic(const Duration(milliseconds: 400), (_) {
        unawaited(_update('status'));
      });
    } catch (error) {
      if (mounted) _showError(error);
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _update(String method, {int? position}) async {
    final file = _file;
    if (file == null) return;
    final update = ++_lastUpdate;
    try {
      final state = await _channel.invokeMapMethod<String, Object?>(method, {
        'path': file.path,
        'position': ?position,
      });
      if (!mounted || state == null || update != _lastUpdate) return;
      setState(() {
        _duration = (state['duration'] as int? ?? 0).clamp(0, 1 << 31);
        _position = (state['position'] as int? ?? 0).clamp(0, _duration);
        _playing = state['playing'] == true;
      });
    } catch (error) {
      if (mounted && update == _lastUpdate) _showError(error);
    }
  }

  void _showError(Object error) {
    _poll?.cancel();
    setState(() {
      _playing = false;
      _error = switch (error) {
        PlatformException(:final message) => message ?? '无法播放录音',
        FormatException(:final message) => message,
        _ => visibleError(error, '无法播放录音'),
      };
    });
  }

  Future<void> _retry() async {
    setState(() {
      _loading = true;
      _error = null;
    });
    await _load;
    final oldFile = _file;
    _file = null;
    await _close(oldFile);
    if (mounted) _startLoading();
  }

  Future<void> _close(File? file) async {
    if (file == null) return;
    try {
      await _channel.invokeMethod<void>('close', {'path': file.path});
    } on PlatformException {
      // The native player can already have been released with the activity.
    } on MissingPluginException {
      // Playback is provided by the Android activity.
    } finally {
      try {
        await file.parent.delete(recursive: true);
      } on FileSystemException {
        // Android can evict its temporary cache at any time.
      }
    }
  }

  @override
  void dispose() {
    _poll?.cancel();
    _cancel.complete();
    final file = _file;
    if (file != null) {
      unawaited(
        _channel
            .invokeMethod<void>('close', {'path': file.path})
            .onError((_, _) {}),
      );
    }
    unawaited(_load.whenComplete(() => _close(_file)));
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    super.build(context);
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final shownPosition = (_seekPosition ?? _position.toDouble()).clamp(
      0.0,
      _duration.toDouble(),
    );
    final progressLabel =
        '${_time(shownPosition.toInt())} / ${_time(_duration)}';
    return Material(
      color: phoneControlSurface(colors),
      borderRadius: BorderRadius.circular(26),
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 7),
        child: ConstrainedBox(
          constraints: const BoxConstraints(minHeight: 44),
          child: _loading
              ? const Center(
                  child: Padding(
                    padding: EdgeInsets.symmetric(horizontal: 12),
                    child: LinearProgressIndicator(semanticsLabel: '正在加载录音'),
                  ),
                )
              : _error != null
              ? Row(
                  children: [
                    const SizedBox(width: 8),
                    Expanded(child: Text(_error!)),
                    TextButton(onPressed: _retry, child: const Text('重试')),
                  ],
                )
              : Row(
                  children: [
                    IconButton.filled(
                      tooltip: _playing ? '暂停录音' : '继续播放录音',
                      onPressed: () => _update(_playing ? 'pause' : 'play'),
                      icon: Icon(_playing ? Icons.pause : Icons.play_arrow),
                    ),
                    Expanded(
                      child: SliderTheme(
                        data: SliderTheme.of(context).copyWith(
                          trackHeight: 5,
                          activeTrackColor: colors.primary,
                          inactiveTrackColor: colors.outlineVariant,
                          showValueIndicator: ShowValueIndicator.never,
                          thumbShape: SliderComponentShape.noThumb,
                        ),
                        child: Slider(
                          value: shownPosition.toDouble(),
                          max: _duration == 0 ? 1 : _duration.toDouble(),
                          semanticFormatterCallback: (value) =>
                              _time(value.toInt()),
                          onChanged: _duration == 0
                              ? null
                              : (value) =>
                                    setState(() => _seekPosition = value),
                          onChangeEnd: (value) async {
                            await _update('seek', position: value.round());
                            if (mounted) setState(() => _seekPosition = null);
                          },
                        ),
                      ),
                    ),
                    Text(
                      progressLabel,
                      style: theme.textTheme.bodySmall?.copyWith(
                        color: colors.onSurfaceVariant,
                      ),
                    ),
                    const SizedBox(width: 5),
                  ],
                ),
        ),
      ),
    );
  }
}

String _time(int milliseconds) {
  final seconds = milliseconds ~/ 1000;
  return '${seconds ~/ 60}:${(seconds % 60).toString().padLeft(2, '0')}';
}
