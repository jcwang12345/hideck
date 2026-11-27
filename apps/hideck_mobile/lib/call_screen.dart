import 'dart:async';

// Keep the same Material API as the rest of the Android app.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'call_presentation.dart';
import 'dial_controller.dart';

class IncomingCallScreen extends StatelessWidget {
  const IncomingCallScreen({
    super.key,
    required this.caller,
    required this.submitting,
    required this.onAnswer,
    required this.onReject,
  });

  final String caller;
  final bool submitting;
  final VoidCallback onAnswer;
  final VoidCallback onReject;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    return PopScope(
      canPop: false,
      child: Scaffold(
        backgroundColor: colors.surface,
        body: SafeArea(
          child: Center(
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 480),
              child: Padding(
                padding: const EdgeInsets.symmetric(horizontal: 24),
                child: Column(
                  children: [
                    Expanded(
                      child: Center(
                        child: SingleChildScrollView(
                          padding: const EdgeInsets.symmetric(vertical: 20),
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Icon(
                                Icons.account_circle_outlined,
                                size: 88,
                                color: colors.primary,
                              ),
                              const SizedBox(height: 24),
                              Text('来电', style: theme.textTheme.titleLarge),
                              const SizedBox(height: 12),
                              Semantics(
                                liveRegion: true,
                                child: Text(
                                  caller.trim().isEmpty ? '未知号码' : caller,
                                  textAlign: TextAlign.center,
                                  style: theme.textTheme.headlineLarge,
                                ),
                              ),
                            ],
                          ),
                        ),
                      ),
                    ),
                    Padding(
                      padding: const EdgeInsets.only(top: 12, bottom: 36),
                      child: Row(
                        children: [
                          Expanded(
                            child: FilledButton.icon(
                              onPressed: submitting ? null : onReject,
                              style: FilledButton.styleFrom(
                                minimumSize: const Size(0, 56),
                                backgroundColor: colors.error,
                                foregroundColor: colors.onError,
                              ),
                              icon: const Icon(Icons.call_end),
                              label: const Text('拒接'),
                            ),
                          ),
                          const SizedBox(width: 18),
                          Expanded(
                            child: FilledButton.icon(
                              onPressed: submitting ? null : onAnswer,
                              style: FilledButton.styleFrom(
                                minimumSize: const Size(0, 56),
                                backgroundColor: const Color(0xff176b45),
                                foregroundColor: Colors.white,
                              ),
                              icon: const Icon(Icons.call),
                              label: const Text('接听'),
                            ),
                          ),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class CallScreen extends StatefulWidget {
  const CallScreen({super.key, required this.controller});

  final DialController controller;

  @override
  State<CallScreen> createState() => _CallScreenState();
}

class _CallScreenState extends State<CallScreen> {
  bool _keypadOpen = false;
  Timer? _clock;

  DialController get _dial => widget.controller;

  String get _status => switch (_dial.phase) {
    DialPhase.preparing => '正在准备手机音频',
    DialPhase.submitting => _dial.answering ? '正在接听' : '正在分配线路',
    DialPhase.uncertain => '正在确认呼叫状态',
    DialPhase.active => callStatus(_dial.call?.status ?? ''),
    DialPhase.ending => '正在结束通话',
    DialPhase.idle => '通话已结束',
  };

  @override
  void initState() {
    super.initState();
    _updateClock();
  }

  @override
  void didUpdateWidget(CallScreen oldWidget) {
    super.didUpdateWidget(oldWidget);
    _updateClock();
  }

  void _updateClock() {
    if (_dial.call?.answeredAt != null && _dial.phase == DialPhase.active) {
      _clock ??= Timer.periodic(const Duration(seconds: 1), (_) {
        setState(() {});
      });
    } else {
      _clock?.cancel();
      _clock = null;
    }
  }

  @override
  void dispose() {
    _clock?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final active = _dial.phase == DialPhase.active;
    final connected = active && _dial.call?.status == 'connected';
    final showKeypad = connected && _keypadOpen;
    final answeredAt = _dial.call?.answeredAt;
    final peer = _dial.currentPeer;
    final surface = phoneScreenSurface(colors);
    return PopScope(
      canPop: false,
      child: Scaffold(
        backgroundColor: surface,
        appBar: phoneScreenAppBar(context, '通话'),
        body: SafeArea(
          top: false,
          child: Center(
            child: ConstrainedBox(
              constraints: const BoxConstraints(maxWidth: 460),
              child: LayoutBuilder(
                builder: (context, constraints) {
                  final compact = constraints.maxHeight < 620;
                  return Column(
                    children: [
                      Expanded(
                        child: ListView(
                          padding: EdgeInsets.fromLTRB(
                            22,
                            showKeypad || compact ? 18 : 52,
                            22,
                            8,
                          ),
                          children: [
                            Align(
                              child: CircleAvatar(
                                radius: showKeypad ? 36 : 54,
                                backgroundColor: phoneControlSurface(colors),
                                foregroundColor: colors.primary,
                                child: Icon(
                                  Icons.person_outline_rounded,
                                  size: showKeypad ? 39 : 51,
                                ),
                              ),
                            ),
                            SizedBox(height: showKeypad ? 10 : 23),
                            Text(
                              peer.isEmpty ? '未知号码' : peer,
                              textAlign: TextAlign.center,
                              style: theme.textTheme.headlineMedium?.copyWith(
                                fontWeight: FontWeight.w600,
                                fontSize: 34,
                              ),
                            ),
                            const SizedBox(height: 9),
                            Semantics(
                              liveRegion: true,
                              child: Text(
                                answeredAt != null && active
                                    ? '$_status · ${_elapsed(answeredAt)}'
                                    : _status,
                                textAlign: TextAlign.center,
                                style: theme.textTheme.titleMedium?.copyWith(
                                  color: colors.onSurfaceVariant,
                                ),
                              ),
                            ),
                            if (_dial.message.isNotEmpty)
                              Padding(
                                padding: const EdgeInsets.only(top: 8),
                                child: Text(
                                  _dial.message,
                                  textAlign: TextAlign.center,
                                ),
                              ),
                            if (showKeypad) ...[
                              const SizedBox(height: 14),
                              PhoneKeypad(
                                keySize: compact ? 48 : 55,
                                onDigit: (digit) =>
                                    unawaited(_dial.sendDtmf(digit)),
                                showLetters: false,
                              ),
                            ],
                            if (connected)
                              Padding(
                                padding: const EdgeInsets.only(top: 13),
                                child: Text(
                                  '发送 ${_dial.packetCounts.sent} 包 · 接收 ${_dial.packetCounts.received} 包',
                                  textAlign: TextAlign.center,
                                  style: theme.textTheme.bodySmall?.copyWith(
                                    color: colors.onSurfaceVariant,
                                  ),
                                ),
                              ),
                          ],
                        ),
                      ),
                      Padding(
                        padding: const EdgeInsets.symmetric(horizontal: 20),
                        child: Row(
                          mainAxisAlignment: MainAxisAlignment.spaceEvenly,
                          children: [
                            _CallControl(
                              key: const Key('call-mute'),
                              size: compact ? 60 : 86,
                              icon: _dial.muted
                                  ? Icons.mic_off_outlined
                                  : Icons.mic_none_rounded,
                              label: '静音',
                              selected: _dial.muted,
                              onPressed: active ? _dial.toggleMute : null,
                            ),
                            _CallControl(
                              key: const Key('call-speaker'),
                              size: compact ? 60 : 86,
                              icon: Icons.volume_up_outlined,
                              label: '扬声器',
                              selected: _dial.loudspeaker,
                              onPressed: active
                                  ? () => unawaited(_dial.toggleSpeaker())
                                  : null,
                            ),
                            _CallControl(
                              key: const Key('call-keypad'),
                              size: compact ? 60 : 86,
                              icon: Icons.dialpad,
                              label: '键盘',
                              selected: showKeypad,
                              onPressed: connected
                                  ? () => setState(
                                      () => _keypadOpen = !showKeypad,
                                    )
                                  : null,
                            ),
                          ],
                        ),
                      ),
                      SizedBox(height: compact ? 24 : 56),
                      _CallControl(
                        key: const Key('call-hangup'),
                        size: compact ? 67 : 84,
                        icon: Icons.call_end,
                        label: '挂断',
                        isHangup: true,
                        onPressed: active ? _dial.hangup : null,
                      ),
                      SizedBox(height: compact ? 18 : 46),
                    ],
                  );
                },
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _CallControl extends StatelessWidget {
  const _CallControl({
    super.key,
    required this.icon,
    required this.size,
    required this.label,
    required this.onPressed,
    this.selected = false,
    this.isHangup = false,
  });

  final IconData icon;
  final double size;
  final String label;
  final VoidCallback? onPressed;
  final bool selected;
  final bool isHangup;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final enabled = onPressed != null;
    final fill = isHangup
        ? const Color(0xffbe353d)
        : selected
        ? colors.primary
        : phoneControlSurface(colors);
    final ink = isHangup
        ? Colors.white
        : selected
        ? colors.onPrimary
        : colors.primary;
    return Semantics(
      label: label,
      button: true,
      enabled: enabled,
      toggled: isHangup ? null : selected,
      onTap: onPressed,
      excludeSemantics: true,
      child: InkWell(
        borderRadius: BorderRadius.circular(22),
        onTap: onPressed,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            SizedBox.square(
              dimension: size,
              child: DecoratedBox(
                decoration: BoxDecoration(
                  color: enabled || !isHangup
                      ? fill
                      : fill.withValues(alpha: 0.35),
                  shape: BoxShape.circle,
                ),
                child: Icon(
                  icon,
                  size: size * 0.42,
                  color: enabled
                      ? ink
                      : isHangup
                      ? Colors.white
                      : colors.onSurfaceVariant.withValues(alpha: 0.57),
                ),
              ),
            ),
            const SizedBox(height: 7),
            Text(
              label,
              style: theme.textTheme.bodyMedium?.copyWith(
                fontSize: 15,
                color: enabled
                    ? colors.onSurfaceVariant
                    : colors.onSurfaceVariant.withValues(alpha: 0.66),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

Color phoneScreenSurface(ColorScheme colors) =>
    colors.brightness == Brightness.dark
    ? colors.surface
    : const Color(0xfff3f7fa);

Color phoneControlSurface(ColorScheme colors) =>
    colors.brightness == Brightness.dark
    ? colors.surfaceContainerHigh
    : const Color(0xffe6eef3);

AppBar phoneScreenAppBar(BuildContext context, String title) {
  final theme = Theme.of(context);
  final compact = MediaQuery.sizeOf(context).height < 720;
  return AppBar(
    title: Padding(
      padding: EdgeInsets.only(top: compact ? 0 : 32),
      child: Text(title),
    ),
    titleSpacing: 22,
    toolbarHeight: compact ? 56 : 88,
    titleTextStyle: theme.textTheme.headlineSmall?.copyWith(
      color: theme.colorScheme.onSurface,
      fontSize: 26,
      fontWeight: FontWeight.w600,
    ),
    backgroundColor: phoneScreenSurface(theme.colorScheme),
    automaticallyImplyLeading: false,
  );
}

String _elapsed(DateTime answeredAt) {
  final elapsed = DateTime.now().difference(answeredAt);
  final seconds = elapsed.isNegative ? 0 : elapsed.inSeconds;
  return '${(seconds ~/ 60).toString().padLeft(2, '0')}:${(seconds % 60).toString().padLeft(2, '0')}';
}

class PhoneKeypad extends StatelessWidget {
  const PhoneKeypad({
    super.key,
    required this.onDigit,
    required this.keySize,
    this.onLongZero,
    this.showLetters = true,
    this.digitSize,
    this.rowSpacing,
  });

  final ValueChanged<String> onDigit;
  final double keySize;
  final VoidCallback? onLongZero;
  final bool showLetters;
  final double? digitSize;
  final double? rowSpacing;

  static const _digits = '123456789*0#';
  static const _letters = [
    '',
    'ABC',
    'DEF',
    'GHI',
    'JKL',
    'MNO',
    'PQRS',
    'TUV',
    'WXYZ',
    '',
    '+',
    '',
  ];

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return LayoutBuilder(
      builder: (context, constraints) {
        final size = keySize
            .clamp(0, (constraints.maxWidth - 24) / 3)
            .toDouble();
        return Column(
          children: [
            for (var row = 0; row < 4; row++) ...[
              if (row != 0)
                SizedBox(height: rowSpacing ?? (size < 65 ? 8 : 13)),
              Row(
                mainAxisAlignment: MainAxisAlignment.spaceEvenly,
                children: [
                  for (var index = row * 3; index < row * 3 + 3; index++)
                    SizedBox.square(
                      dimension: size,
                      child: FilledButton.tonal(
                        onPressed: () => onDigit(_digits[index]),
                        onLongPress: _digits[index] == '0' ? onLongZero : null,
                        style: FilledButton.styleFrom(
                          shape: const CircleBorder(),
                          backgroundColor: phoneControlSurface(colors),
                          foregroundColor: colors.onSurface,
                          padding: EdgeInsets.zero,
                          minimumSize: Size.zero,
                        ),
                        child: FittedBox(
                          fit: BoxFit.scaleDown,
                          child: Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Text(
                                _digits[index],
                                style: TextStyle(
                                  fontSize: digitSize ?? (size < 65 ? 25 : 34),
                                  fontWeight: FontWeight.w500,
                                  height: 1.04,
                                ),
                              ),
                              if (showLetters && _letters[index].isNotEmpty)
                                Text(
                                  _letters[index],
                                  style: TextStyle(
                                    color: colors.onSurfaceVariant,
                                    fontSize: size < 65 ? 9 : 12,
                                    letterSpacing: 0.7,
                                  ),
                                ),
                            ],
                          ),
                        ),
                      ),
                    ),
                ],
              ),
            ],
          ],
        );
      },
    );
  }
}
