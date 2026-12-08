import 'dart:convert';
import 'dart:io';
import 'dart:ui' as ui;

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:hideck_mobile/sms_screen.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

const _peer = '+12025550168';
const _sender = '+12025550142';
const _senderLabel = '+1 202 555 0142';
const _otherSender = '+12025550175';
const _draft = '我已经到楼下了。';
const _captureKey = Key('sms-capture');

class _SmsFixture {
  _SmsFixture({this.rejectFirst = false});

  final bool rejectFirst;
  final posts = <JsonObject>[];
  final readReceipts = <JsonObject>[];
  final timestamp = DateTime.now()
      .subtract(const Duration(minutes: 4))
      .toIso8601String();

  late final api = HideckApi(
    client: MockClient(_dispatch),
    eventClient: () =>
        MockClient((_) async => http.Response(': connected\n\n', 200)),
  )..token = 'fixture-token';

  Future<http.Response> _dispatch(http.Request request) async {
    expect(request.headers['authorization'], 'Bearer fixture-token');
    final path = request.url.path;
    final method = request.method;
    if (path == '/api/sms/send' && method == 'POST') {
      posts.add(object(jsonDecode(request.body)));
      if (rejectFirst && posts.length == 1) {
        return _json({
          'status': 'error',
          'code': 'sms_rate_limited',
          'message': 'America/New_York 08:00–21:00 禁止发送短信',
        }, 429);
      }
      if (!rejectFirst) {
        return _json({
          'status': 'uncertain',
          'delivery_state': 'partial_ack',
        }, 202);
      }
      return _json({
        'status': 'ok',
        'delivery_state': 'acked',
        'destination': _peer,
      });
    }
    if (path == '/api/sms/thread') {
      expect(request.url.queryParameters['iccid'], 'iccid-first');
      expect(request.url.queryParameters['peer'], _peer);
      if (method == 'PATCH') {
        readReceipts.add(object(jsonDecode(request.body)));
        return _json({'status': 'ok'});
      }
      return _json([
        {
          'id': 2,
          'type': 1,
          'status': readReceipts.isEmpty ? 0 : 1,
          'content': '到门口了。',
          'timestamp': timestamp,
        },
      ]);
    }
    switch (path) {
      case '/api/sms/contacts':
        return _json([
          {
            'iccid': 'iccid-first',
            'peer': _peer,
            'local_phone': _sender,
            'last_content': '到门口了。',
            'last_timestamp': timestamp,
            'unread_count': readReceipts.isEmpty ? 1 : 0,
          },
          {
            'iccid': 'iccid-second',
            'peer': '+12025550169',
            'local_phone': _otherSender,
            'last_content': '周末见。',
            'last_timestamp': timestamp,
            'unread_count': 0,
          },
          {
            'iccid': 'iccid-second',
            'peer': '+12025550170',
            'local_phone': _otherSender,
            'last_content': '我稍后回复。',
            'last_timestamp': timestamp,
            'unread_count': 0,
          },
        ]);
      case '/api/number-pools':
        return _json({
          'number_pools': [
            {
              'id': 'pool-first',
              'enabled': true,
              'members': [
                _line('first', _sender),
                _line('inactive', '+12025550199', active: false),
              ],
            },
            {
              'id': 'pool-second',
              'enabled': true,
              'members': [_line('second', _otherSender)],
            },
            {
              'id': 'pool-disabled',
              'enabled': false,
              'members': [_line('denied', '+12025550198')],
            },
          ],
        });
      case '/api/phone/contacts':
        return _json({
          'contacts': [
            {'name': '林晓', 'number': _peer},
            {'name': '陈明', 'number': '+12025550169'},
            {'name': '周宁', 'number': '+12025550170'},
          ],
        });
      case '/api/phone/dispatch-status':
        return _json({'authorized': true});
      case '/api/phone/calls/active':
        return _json({'calls': []});
      default:
        fail('Unexpected request ${request.method} ${request.url}');
    }
  }
}

JsonObject _line(String id, String number, {bool active = true}) => {
  'enabled': true,
  'number': {'id': id, 'e164': number, 'status': 'available'},
  'profile': {'present': true, 'active': active},
  'card': {'id': id},
};

http.Response _json(Object value, [int status = 200]) => http.Response(
  jsonEncode(value),
  status,
  headers: {'content-type': 'application/json; charset=utf-8'},
);

final _captureDir = Platform.environment['SMS_CAPTURE_DIR'];
final _fontPath = Platform.environment['SMS_CAPTURE_FONT'];
final _iconsPath = Platform.environment['SMS_CAPTURE_ICONS'];

Future<void> _mount(
  WidgetTester tester,
  _SmsFixture fixture, {
  Size size = const Size(390, 844),
}) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.resetPhysicalSize);
  addTearDown(tester.view.resetDevicePixelRatio);
  await tester.pumpWidget(
    RepaintBoundary(
      key: _captureKey,
      child: MaterialApp(
        debugShowCheckedModeBanner: false,
        theme: ThemeData(
          colorSchemeSeed: const Color(0xff12658a),
          fontFamily: _fontPath == null ? null : 'SmsQACJK',
        ),
        home: MemberHome(
          api: fixture.api,
          user: {'username': 'member'},
          signOut: () async {},
        ),
      ),
    ),
  );
  await tester.pumpAndSettle();
  await tester.tap(
    find.descendant(of: find.byType(NavigationBar), matching: find.text('短信')),
  );
  await tester.pumpAndSettle();
}

Future<void> _capture(WidgetTester tester, String name) async {
  if (_captureDir == null) return;
  await tester.runAsync(() async {
    final boundary = tester.renderObject<RenderRepaintBoundary>(
      find.byKey(_captureKey),
    );
    final image = await boundary.toImage(pixelRatio: 2);
    final bytes = await image.toByteData(format: ui.ImageByteFormat.png);
    image.dispose();
    await File(
      '$_captureDir/$name.png',
    ).writeAsBytes(bytes!.buffer.asUint8List());
  });
}

void main() {
  if (_fontPath != null) {
    setUpAll(() async {
      final bytes = ByteData.sublistView(await File(_fontPath!).readAsBytes());
      await (FontLoader('SmsQACJK')..addFont(Future.value(bytes))).load();
      if (_iconsPath case final path?) {
        final icons = ByteData.sublistView(await File(path).readAsBytes());
        await (FontLoader(
          'MaterialIcons',
        )..addFont(Future.value(icons))).load();
      }
    });
  }

  test(
    'SMS estimates GSM extension characters and Chinese UTF-16 fragments',
    () {
      expect(smsLengthHint(_draft), '8 字 · 1 条');
      expect(smsLengthHint('a' * 160), '160 字 · 1 条');
      expect(smsLengthHint('^' * 81), '81 字 · 2 条');
      expect(smsLengthHint('😊' * 36), '36 字 · 2 条');
    },
  );

  test('a dropped response stays unconfirmed without resubmission', () async {
    var attempts = 0;
    final api = HideckApi(
      client: MockClient((_) async {
        attempts++;
        throw http.ClientException('connection lost');
      }),
    );
    addTearDown(api.dispose);
    final result = await api.sendSms(
      const SmsSender('pool-first', 'first', _sender, true),
      _peer,
      _draft,
    );
    expect(result.status, SmsSubmission.uncertain);
    expect(attempts, 1);
  });

  test(
    'marketing SMS reports queue acceptance without claiming submission',
    () async {
      final api = HideckApi(
        client: MockClient((request) async {
          expect(object(jsonDecode(request.body))['purpose'], 'marketing');
          return _json({'status': 'queued', 'message': '短信已排队'}, 202);
        }),
      );
      addTearDown(api.dispose);
      final result = await api.sendSms(
        const SmsSender('pool-first', 'first', _sender, true),
        _peer,
        _draft,
      );
      expect(result.status, SmsSubmission.queued);
      expect(result.notice, '短信已排队');
    },
  );

  testWidgets(
    'filter and reply use the original authorized line and show unconfirmed results',
    (tester) async {
      final fixture = _SmsFixture();
      await _mount(tester, fixture);
      await _capture(tester, 'inbox');
      expect(find.text('林晓'), findsOneWidget);
      await tester.tap(find.text('尾号 0175').first);
      await tester.pumpAndSettle();
      expect(find.text('林晓'), findsNothing);
      expect(find.text('陈明'), findsOneWidget);
      await tester.tap(find.text('全部号码'));
      await tester.pumpAndSettle();
      await tester.tap(find.byTooltip('搜索短信'));
      await tester.pumpAndSettle();
      await tester.enterText(find.byType(TextField), '林');
      await tester.pumpAndSettle();
      expect(find.text('陈明'), findsNothing);
      await tester.tap(find.text('林晓'));
      await tester.pumpAndSettle();
      expect(fixture.readReceipts, [
        {
          'message_ids': [2],
        },
      ]);
      expect(find.text(_senderLabel), findsOneWidget);
      await tester.enterText(find.byKey(const Key('sms-reply-draft')), _draft);
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('sms-reply')));
      await tester.pumpAndSettle();
      FocusManager.instance.primaryFocus?.unfocus();
      await tester.pumpAndSettle();
      expect(fixture.posts, [
        {
          'pool_id': 'pool-first',
          'number_id': 'first',
          'phone': _peer,
          'message': _draft,
          'purpose': 'reply',
          'reply_to_id': 2,
        },
      ]);
      expect(find.text('发送结果待确认'), findsOneWidget);
      expect(find.text('请勿重复发送'), findsOneWidget);
      expect(find.text('重试'), findsNothing);
      await _capture(tester, 'thread');
      await tester.tap(find.byType(BackButton));
      await tester.pumpAndSettle();
      expect(find.byKey(const Key('new-sms')), findsOneWidget);
      expect(tester.takeException(), isNull);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
    'compose picks a contact and sender, keeps a rejected draft, then submits',
    (tester) async {
      final fixture = _SmsFixture(rejectFirst: true);
      await _mount(tester, fixture);
      await tester.tap(find.byKey(const Key('new-sms')));
      await tester.pumpAndSettle();
      final submit = find.byKey(const Key('sms-submit'));
      expect(tester.widget<FilledButton>(submit).onPressed, isNull);
      await tester.tap(find.text('电话本'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('林晓'));
      await tester.pumpAndSettle();
      await tester.tap(find.byKey(const Key('sms-sender')));
      await tester.pumpAndSettle();
      expect(find.text('+12025550199'), findsNothing);
      expect(find.text('+12025550198'), findsNothing);
      await tester.tap(find.text(_senderLabel).last);
      await tester.pumpAndSettle();
      await tester.enterText(find.byKey(const Key('sms-draft')), _draft);
      FocusManager.instance.primaryFocus?.unfocus();
      await tester.pumpAndSettle();
      expect(find.text('8 字 · 1 条'), findsOneWidget);
      await _capture(tester, 'compose');
      await tester.tap(submit);
      await tester.pumpAndSettle();
      expect(find.text('美东时间 08:00–21:00 禁止发送短信'), findsOneWidget);
      expect(find.text(_draft), findsOneWidget);
      expect(fixture.posts, hasLength(1));
      await tester.tap(submit);
      await tester.pumpAndSettle();
      expect(fixture.posts, hasLength(2));
      expect(fixture.posts.last, {
        'pool_id': 'pool-first',
        'number_id': 'first',
        'phone': _peer,
        'message': _draft,
        'purpose': 'marketing',
      });
      expect(
        find.text('已提交', findRichText: true),
        findsNothing,
      ); // Status includes a timestamp.
      expect(find.textContaining('已提交'), findsOneWidget);
      expect(tester.takeException(), isNull);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets('compose keeps controls readable on a narrow phone', (
    tester,
  ) async {
    final fixture = _SmsFixture();
    await _mount(tester, fixture, size: const Size(320, 640));
    await tester.tap(find.byKey(const Key('new-sms')));
    await tester.pumpAndSettle();
    expect(
      tester.getRect(find.byKey(const Key('sms-submit'))).bottom,
      lessThan(640),
    );
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
