import 'dart:async';
import 'dart:convert';
import 'dart:io';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

const _fileName = 'call_wwan3_sample.mp3';

void main() {
  testWidgets('每条通话记录显示手机时区的完整日期和时间', (tester) async {
    const startedAt = '2026-12-10T16:05:00Z';
    final dateTime = DateTime.parse(
      startedAt,
    ).toLocal().toIso8601String().substring(0, 16).replaceFirst('T', ' ');
    final api = HideckApi(
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'records': [
              {
                'call_id': 'outbound',
                'direction': 'outbound',
                'status': 'completed',
                'started_at': startedAt,
              },
              {
                'call_id': 'missed',
                'direction': 'inbound',
                'status': 'missed',
                'started_at': startedAt,
              },
            ],
          }),
          200,
          headers: {'content-type': 'application/json; charset=utf-8'},
        ),
      ),
    );
    addTearDown(api.dispose);
    await tester.binding.setSurfaceSize(const Size(320, 640));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (_) {}),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text(dateTime), findsNWidgets(2));
  });

  testWidgets('通话记录区分主叫忙线、被叫未接和已接通后的中断', (tester) async {
    final api = HideckApi(
      client: MockClient(
        (_) async => http.Response(
          jsonEncode({
            'records': [
              {
                'call_id': 'outbound-busy',
                'direction': 'outbound',
                'status': 'failed',
                'sip_code': 486,
                'end_reason': 'IMS 486 Busy Here',
              },
              {
                'call_id': 'inbound-busy',
                'direction': 'inbound',
                'status': 'busy',
                'end_reason': 'device_busy',
              },
              {
                'call_id': 'connected-then-failed',
                'direction': 'outbound',
                'status': 'failed',
                'sip_code': 486,
                'answered_at': '2026-11-26T02:17:17Z',
              },
            ],
          }),
          200,
          headers: {'content-type': 'application/json; charset=utf-8'},
        ),
      ),
    );
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (_) {}),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('呼出 · 对方忙线', findRichText: true), findsOneWidget);
    expect(find.text('未接（忙线）', findRichText: true), findsOneWidget);
    expect(find.text('呼出 · 通话中断', findRichText: true), findsOneWidget);
    expect(find.textContaining('486', findRichText: true), findsNothing);
  });

  testWidgets('history translates call outcomes and hides network details', (
    tester,
  ) async {
    final fixtures = [
      (
        peer: '尾号 8805',
        status: 'failed',
        answered: false,
        reason: 'local_hangup',
        expected: '已挂断',
      ),
      (
        peer: '正常挂断',
        status: 'completed',
        answered: true,
        reason: 'local_hangup',
        expected: '已挂断',
      ),
      (
        peer: '对方结束',
        status: 'completed',
        answered: true,
        reason: 'remote_bye',
        expected: '对方已挂断',
      ),
      (
        peer: '接通后断线',
        status: 'failed',
        answered: true,
        reason: 'IMS 503 SIP SDP Protocol Error',
        expected: '通话中断',
      ),
      (
        peer: '拨号失败',
        status: 'failed',
        answered: false,
        reason: 'IMS 503 SIP SDP Protocol Error',
        expected: '呼叫失败',
      ),
    ];
    final api = HideckApi(
      client: MockClient((request) async {
        expect(request.url.path, '/api/phone/history');
        return http.Response(
          jsonEncode({
            'records': [
              for (final call in fixtures)
                {
                  'call_id': call.peer,
                  'peer': call.peer,
                  'status': call.status,
                  'end_reason': call.reason,
                  if (call.answered) 'answered_at': '2026-11-26T02:17:17Z',
                },
            ],
          }),
          200,
          headers: {'content-type': 'application/json; charset=utf-8'},
        );
      }),
    );
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (_) {}),
        ),
      ),
    );
    await tester.pumpAndSettle();
    for (final call in fixtures) {
      expect(
        find.descendant(
          of: find.byKey(ValueKey(call.peer)),
          matching: find.text(call.expected, findRichText: true),
        ),
        findsOneWidget,
      );
      expect(find.textContaining(call.reason), findsNothing);
    }
  });

  testWidgets('history shows recording control and plays on demand', (
    tester,
  ) async {
    final temp = Directory.systemTemp.createTempSync('hideck-recording-test-');
    addTearDown(() => temp.deleteSync(recursive: true));
    const storageChannel = MethodChannel('plugins.flutter.io/path_provider');
    const playerChannel = MethodChannel('hideck/recording');
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(storageChannel, (call) async {
      expect(call.method, 'getTemporaryDirectory');
      return temp.path;
    });
    var closed = false;
    bool playing = false;
    const audio = [73, 68, 51, 0, 0, 0];
    messenger.setMockMethodCallHandler(playerChannel, (call) async {
      if (call.method == 'open') {
        final file = File(call.arguments['path'] as String);
        expect(file.readAsBytesSync(), audio);
        expect(file.parent.parent.path, temp.path);
        return null;
      }
      if (call.method == 'close') {
        closed = true;
        return null;
      }
      if (call.method == 'play') {
        playing = true;
      }
      if (call.method == 'pause') playing = false;
      return {'duration': 12000, 'position': 1000, 'playing': playing};
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(storageChannel, null);
      messenger.setMockMethodCallHandler(playerChannel, null);
    });

    var downloads = 0;
    final api = HideckApi(
      client: MockClient((request) async {
        expect(request.headers['authorization'], 'Bearer session');
        if (request.url.path == '/api/phone/history') {
          return http.Response(
            jsonEncode({
              'records': [
                {
                  'call_id': 'stored',
                  'peer': '5550100',
                  'recording_name': _fileName,
                },
                {
                  'call_id': 'empty',
                  'peer': '5550101',
                  'recording_error': '无音频帧',
                },
              ],
            }),
            200,
            headers: {'content-type': 'application/json; charset=utf-8'},
          );
        }
        expect(request.url.path, '/api/phone/recordings/$_fileName');
        expect(request.followRedirects, isFalse);
        downloads++;
        return http.Response.bytes(
          audio,
          200,
          headers: {'content-type': 'audio/mpeg'},
        );
      }),
    )..token = 'session';

    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (_) {}),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.byTooltip('播放录音'), findsOneWidget);
    expect(find.textContaining('录音不可用'), findsOneWidget);
    expect(find.textContaining('无音频帧'), findsNothing);
    expect(downloads, 0);

    await tester.tap(find.byTooltip('播放录音'));
    await _pumpFileIO(tester, () => playing);
    expect(downloads, 1);
    expect(find.text('0:01 / 0:12'), findsOneWidget);
    await tester.tap(find.byTooltip('暂停录音'));
    await tester.pumpAndSettle();
    expect(find.byTooltip('继续播放录音'), findsOneWidget);

    await tester.tap(
      find.descendant(
        of: find.byKey(const ValueKey('stored')),
        matching: find.byTooltip('通话操作'),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('关闭录音播放器'));
    await _pumpFileIO(tester, () => closed && temp.listSync().isEmpty);
    expect(temp.listSync(), isEmpty);
    expect(find.byTooltip('播放录音'), findsOneWidget);
  });

  testWidgets('history groups local dates and shows billing in details', (
    tester,
  ) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(320, 640);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.view.resetPhysicalSize);
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day, 10, 24);
    final yesterday = DateTime(now.year, now.month, now.day - 1, 18, 6);
    const peer = '+1 202 555 0142';
    final api = HideckApi(
      client: MockClient(
        (request) async => http.Response(
          jsonEncode({
            'records': [
              {
                'call_id': 'completed',
                'started_at': today.toUtc().toIso8601String(),
                'answered_at': today.toUtc().toIso8601String(),
                'direction': 'outbound',
                'peer': peer,
                'source_number': '+12025550147',
                'status': 'completed',
                'end_reason': 'local_hangup',
                'duration_seconds': 38,
                'billing': {
                  'plan_name': '按分钟',
                  'billed_seconds': 40,
                  'charge_cents': 42,
                  'ended_at': today.toUtc().toIso8601String(),
                },
              },
              {
                'call_id': 'missed',
                'started_at': yesterday.toUtc().toIso8601String(),
                'direction': 'inbound',
                'peer': '+12025550175',
                'status': 'missed',
                'duration_seconds': 17,
              },
            ],
          }),
          200,
          headers: {'content-type': 'application/json; charset=utf-8'},
        ),
      ),
    );
    addTearDown(api.dispose);
    String? number;
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (value) => number = value),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('今天 · ${today.month}月${today.day}日'), findsOneWidget);
    expect(
      find.text('昨天 · ${yesterday.month}月${yesterday.day}日'),
      findsOneWidget,
    );
    expect(
      find.text(
        today.toIso8601String().substring(0, 16).replaceFirst('T', ' '),
      ),
      findsOneWidget,
    );
    expect(
      find.text(
        yesterday.toIso8601String().substring(0, 16).replaceFirst('T', ' '),
      ),
      findsOneWidget,
    );
    expect(find.text('呼出 · 已挂断 · 00:38', findRichText: true), findsOneWidget);
    expect(find.text('未接来电', findRichText: true), findsOneWidget);
    expect(find.textContaining('00:17', findRichText: true), findsNothing);
    expect(find.textContaining('¥0.42'), findsNothing);

    final menu = find.descendant(
      of: find.byKey(const ValueKey('completed')),
      matching: find.byTooltip('通话操作'),
    );
    await tester.tap(menu);
    await tester.pumpAndSettle();
    await tester.tap(find.text('通话详情'));
    await tester.pumpAndSettle();
    expect(find.text('本机号码  +12025550147'), findsOneWidget);
    expect(find.text('计费时长  40 秒'), findsOneWidget);
    expect(find.text('通话费用  ¥0.42'), findsOneWidget);
    await tester.tap(find.text('关闭'));
    await tester.pumpAndSettle();
    await tester.tap(menu);
    await tester.pumpAndSettle();
    await tester.tap(find.text('填入拨号盘'));
    await tester.pumpAndSettle();
    expect(number, peer);
  });

  test(
    'recording endpoint keeps a forbidden response out of the player',
    () async {
      final temp = Directory.systemTemp.createTempSync(
        'hideck-recording-test-',
      );
      addTearDown(() => temp.deleteSync(recursive: true));
      final file = File('${temp.path}/recording.mp3');
      final api = HideckApi(
        client: MockClient((_) async => http.Response('', 403)),
      );
      await expectLater(
        api.downloadRecording(
          _fileName,
          file,
          canceled: Completer<void>().future,
        ),
        throwsA(isA<ApiError>().having((error) => error.status, 'status', 403)),
      );
      expect(file.existsSync(), isFalse);
    },
  );
}

Future<void> _pumpFileIO(WidgetTester tester, bool Function() ready) async {
  for (var tries = 0; tries < 50 && !ready(); tries++) {
    await tester.pump();
    await tester.runAsync(
      () => Future<void>.delayed(const Duration(milliseconds: 20)),
    );
  }
  await tester.pump();
}
