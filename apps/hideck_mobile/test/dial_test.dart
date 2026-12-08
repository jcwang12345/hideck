import 'dart:async';
import 'dart:convert';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/rendering.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/call_media.dart';
import 'package:hideck_mobile/phone_audio.dart';
import 'package:hideck_mobile/dial_controller.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

http.Response _json(Object body, [int status = 200]) => http.Response(
  jsonEncode(body),
  status,
  headers: {'content-type': 'application/json; charset=utf-8'},
);

const _callee = '+15551230000';
const _bound = {
  'call_id': 'call-test',
  'media_id': 'media-test',
  'status': 'connected',
  'direction': 'outbound',
  'peer': _callee,
};

class _FakeMedia implements CallMedia {
  _FakeMedia({this.preparation});

  final Future<void>? preparation;
  bool preparedMicrophone = false;
  int closeCount = 0;
  bool bluetooth = false;
  CallAudioOutput output = CallAudioOutput.earpiece;

  @override
  Future<MediaTicket> prepare({required bool microphone}) async {
    preparedMicrophone = microphone;
    if (preparation case final wait?) await wait;
    return const MediaTicket('media-test', 'lease-test', 'answer-test');
  }

  @override
  Future<MediaPackets> packets() async =>
      const MediaPackets(sent: 50, received: 68);

  @override
  Future<void> close() async => closeCount++;

  @override
  void mute(bool enabled) {}

  @override
  Future<CallAudioState> audioOutputs() async => (
    available: [
      CallAudioOutput.earpiece,
      CallAudioOutput.speaker,
      if (bluetooth) CallAudioOutput.bluetooth,
    ],
    current: output,
  );

  @override
  Future<void> selectOutput(CallAudioOutput value) async => output = value;
}

void main() {
  test('按国家选线提交被叫地区和本地号码，由后端选择主叫', () async {
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({
              'authorized': true,
              'managed': true,
              'country_routing': true,
              'dial_countries': [
                {'region': 'MY', 'name': '马来西亚', 'calling_code': 60},
              ],
              'lines': [
                {'id': 'malaysia-line', 'number': '+60123456789'},
              ],
            });
          case ('POST', '/api/phone/call-requests'):
            final body = jsonDecode(request.body) as Map;
            expect(body['callee'], '0123456789');
            expect(body['destination_region'], 'MY');
            expect(body.containsKey('number_id'), isFalse);
            return _json({
              'code': 'destination_country_unavailable',
              'message': '该国家或地区暂无可用线路',
            }, 409);
          default:
            fail('Unexpected request ${request.method} ${request.url.path}');
        }
      }),
    );
    final controller = DialController(api, _FakeMedia());
    addTearDown(api.dispose);
    addTearDown(controller.dispose);
    await controller.refreshAvailability();
    expect(controller.countryRouting, isTrue);
    expect(controller.automaticSelection, isTrue);
    expect(controller.dialCountries.single.name, '马来西亚');
    controller.selectDestinationRegion('MY');
    await controller.dial('0123456789');
    expect(controller.message, '该国家或地区暂无可用线路');
  });

  test('快速返回忙线的外呼结束媒体并提示对方忙线', () async {
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': true});
          case ('POST', '/api/phone/call-requests'):
            return _json({
              'call': {..._bound, 'status': 'busy', 'sip_code': 600},
            }, 202);
          default:
            fail('Unexpected request ${request.method} ${request.url.path}');
        }
      }),
    );
    final media = _FakeMedia();
    final controller = DialController(api, media);
    addTearDown(api.dispose);
    addTearDown(controller.dispose);
    await controller.refreshAvailability();
    await controller.dial(_callee);
    expect(controller.phase, DialPhase.idle);
    expect(controller.message, '对方忙线');
    expect(media.closeCount, 1);
  });

  testWidgets('直接点击通话记录号码会填入拨号盘', (tester) async {
    const incoming = '+8615032658000';
    const outgoing = '+12025550123';
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': true});
          case ('GET', '/api/phone/calls/active'):
            return _json({'calls': []});
          case ('GET', '/api/phone/history'):
            return _json({
              'records': [
                {
                  'call_id': 'incoming',
                  'direction': 'inbound',
                  'peer': incoming,
                },
                {
                  'call_id': 'outgoing',
                  'direction': 'outbound',
                  'peer': outgoing,
                },
                {'call_id': 'unknown', 'direction': 'inbound'},
              ],
            });
          default:
            fail('Unexpected request ${request.method} ${request.url.path}');
        }
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    )..token = 'test-session';
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'username': 'member'},
          signOut: () async {},
          callMedia: _FakeMedia(),
        ),
      ),
    );
    await tester.pumpAndSettle();

    final history = find.widgetWithText(NavigationDestination, '通话');
    final dial = find.byKey(const Key('callee'));
    await tester.tap(history);
    await tester.pumpAndSettle();
    await tester.tap(find.text('未知号码'));
    await tester.pumpAndSettle();
    expect(dial, findsNothing);

    await tester.tap(find.text(incoming));
    await tester.pumpAndSettle();
    expect(tester.widget<TextField>(dial).controller!.text, incoming);

    await tester.tap(history);
    await tester.pumpAndSettle();
    await tester.tap(find.text(outgoing));
    await tester.pumpAndSettle();
    expect(tester.widget<TextField>(dial).controller!.text, outgoing);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  test('套餐主叫默认由后端轮询，手动指定只覆盖本次拨号', () async {
    final requests = <Object?>[];
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({
              'authorized': true,
              'managed': true,
              'next_number_id': 'line-a',
              'lines': [
                {'id': 'line-a', 'number': '+12025550101'},
                {'id': 'line-b', 'number': '+12025550102'},
              ],
            });
          case ('POST', '/api/phone/call-requests'):
            requests.add(jsonDecode(request.body)['number_id']);
            return _json({'call': _bound}, 202);
          case ('DELETE', '/api/phone/calls/call-test'):
            return http.Response('', 204);
          default:
            fail('Unexpected request ${request.method} ${request.url.path}');
        }
      }),
    );
    final controller = DialController(api, _FakeMedia());
    addTearDown(api.dispose);
    addTearDown(controller.dispose);
    await controller.refreshAvailability();
    expect(controller.displayedNumber?.number, '+12025550101');
    expect(controller.canDial, isTrue);
    controller.selectNumber('not-bound');
    await controller.dial(_callee);
    expect(requests, [null]);
    await controller.hangup();
    controller.selectNumber('line-b');
    await controller.dial(_callee);
    expect(requests, [null, 'line-b']);
    await controller.hangup();
    await controller.dial(_callee);
    expect(requests, [null, 'line-b', null]);
  });

  testWidgets('窄屏首屏能按到所有拨号键和呼叫按钮', (tester) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(320, 568);
    tester.view.padding = const FakeViewPadding(top: 40, bottom: 52);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetPadding);
    final api = HideckApi(
      client: MockClient((request) async {
        if (request.url.path == '/api/phone/dispatch-status') {
          return _json({
            'authorized': true,
            'managed': true,
            'next_number_id': 'only',
            'lines': [
              {'id': 'only', 'number': '+120255501021234'},
              {'id': 'another', 'number': '+12025550101'},
            ],
          });
        }
        expect(request.url.path, '/api/phone/calls/active');
        return _json({'calls': []});
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    );
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'username': 'member'},
          signOut: () async {},
          callMedia: _FakeMedia(),
        ),
      ),
    );
    await tester.pumpAndSettle();
    final caller = find.text('+120255501021234');
    expect(
      tester.renderObject<RenderParagraph>(caller).didExceedMaxLines,
      isFalse,
    );
    final viewport = tester.getRect(find.byType(ListView));
    for (final key in '123456789*0#'.split('')) {
      expect(find.text(key).hitTestable(), findsOneWidget, reason: key);
      final bounds = tester.getRect(find.widgetWithText(FilledButton, key));
      expect(bounds.bottom, lessThanOrEqualTo(viewport.bottom), reason: key);
    }
    expect(find.byKey(const Key('dial-two-way')).hitTestable(), findsOneWidget);
    final numberField = find.byKey(const Key('callee'));
    final number = tester.widget<TextField>(numberField).controller!;
    final erase = find.byTooltip('删除末位');
    number.text = '123456789';
    await tester.pump();
    await tester.tap(erase);
    expect(number.text, '12345678');

    final press = await tester.startGesture(tester.getCenter(erase));
    await tester.pump(const Duration(milliseconds: 510));
    expect(number.text, '1234567');
    await tester.pump(const Duration(milliseconds: 180));
    expect(number.text, '12345');
    await press.up();
    await tester.pump(const Duration(milliseconds: 300));
    expect(number.text, '12345');

    final canceled = await tester.startGesture(tester.getCenter(erase));
    await tester.pump(const Duration(milliseconds: 510));
    expect(number.text, '1234');
    await canceled.cancel();
    await tester.pump(const Duration(milliseconds: 300));
    expect(number.text, '1234');
    expect(tester.takeException(), isNull);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('拨号后进入通话页，挂断后回到拨号盘', (tester) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(390, 844);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.view.resetPhysicalSize);
    final preparation = Completer<void>();
    final media = _FakeMedia(preparation: preparation.future);
    JsonObject? active;
    JsonObject? lastRecord;
    String? sentDigit;
    var hangups = 0;
    var dials = 0;
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({
              'authorized': true,
              'managed': true,
              'next_number_id': 'line-a',
              'lines': [
                {'id': 'line-a', 'number': '+12025550101'},
                {'id': 'line-b', 'number': '+12025550102'},
              ],
            });
          case ('GET', '/api/phone/calls/active'):
            return _json({
              'calls': [?active],
            });
          case ('GET', '/api/phone/history'):
            return _json({
              'records': [?lastRecord],
            });
          case ('POST', '/api/phone/call-requests'):
            expect(
              jsonDecode(request.body)['number_id'],
              dials++ == 0 ? 'line-b' : null,
            );
            active = {..._bound, 'status': 'calling'};
            return _json({'call': active}, 202);
          case ('POST', '/api/phone/calls/call-test/dtmf'):
            sentDigit = jsonDecode(request.body)['digit'] as String;
            return http.Response('', 204);
          case ('DELETE', '/api/phone/calls/call-test'):
            hangups++;
            active = null;
            return http.Response('', 204);
        }
        fail('Unexpected request ${request.method} ${request.url.path}');
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    );
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'username': 'member'},
          signOut: () async {},
          callMedia: media,
        ),
      ),
    );
    await tester.pumpAndSettle();

    final dial = find.byKey(const Key('dial-two-way'));
    final number = find.byKey(const Key('callee'));
    final selector = find.byKey(const Key('caller-line-selector'));
    expect(find.text('仅听呼叫'), findsNothing);
    expect(find.text('双向呼叫'), findsNothing);
    expect(tester.widget<IconButton>(dial).onPressed, isNotNull);
    expect(find.text('+12025550101'), findsOneWidget);
    await tester.tap(selector);
    await tester.pumpAndSettle();
    await tester.tap(
      find.widgetWithText(CheckedPopupMenuItem<String>, '+12025550102'),
    );
    await tester.pumpAndSettle();
    expect(find.text('+12025550102'), findsOneWidget);
    await tester.tap(dial);
    await tester.pumpAndSettle();
    expect(find.textContaining('请输入有效的被叫号码'), findsOneWidget);
    expect(find.byType(NavigationBar), findsOneWidget);

    await tester.enterText(number, _callee);
    await tester.tap(dial);
    await tester.pumpAndSettle();
    expect(find.text('通话'), findsOneWidget);
    expect(find.text(_callee), findsOneWidget);
    expect(find.text('正在准备手机音频'), findsOneWidget);
    expect(find.byType(NavigationBar), findsNothing);
    expect(number, findsNothing);
    for (final label in ['静音', '音频输出', '键盘', '挂断']) {
      expect(find.text(label), findsOneWidget);
    }

    preparation.complete();
    await tester.pumpAndSettle();
    expect(find.text('正在呼叫'), findsOneWidget);
    final keypad = find.byKey(const Key('call-keypad'));
    final keypadTap = find.descendant(
      of: keypad,
      matching: find.byType(InkWell),
    );
    expect(tester.widget<InkWell>(keypadTap).onTap, isNull);
    final keypadPosition = tester.getTopLeft(keypad);
    active = {
      ..._bound,
      'answered_at': DateTime.now().toUtc().toIso8601String(),
    };
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(find.textContaining('已接通 · 00:'), findsOneWidget);
    expect(find.text('听筒'), findsOneWidget);
    expect(find.text('静音'), findsOneWidget);
    expect(find.text('2'), findsNothing);

    expect(tester.getTopLeft(keypad), keypadPosition);
    expect(tester.widget<InkWell>(keypadTap).onTap, isNotNull);
    await tester.tap(keypad);
    await tester.pumpAndSettle();
    await tester.ensureVisible(find.text('2'));
    await tester.tap(find.text('2'));
    await tester.pumpAndSettle();
    expect(sentDigit, '2');
    await tester.tap(find.text('挂断'));
    await tester.pumpAndSettle();
    expect(hangups, 1);
    expect(number, findsOneWidget);
    expect(tester.widget<TextField>(number).controller?.text, _callee);
    expect(find.byType(NavigationBar), findsOneWidget);
    expect(find.text('已挂断'), findsOneWidget);

    await tester.tap(dial);
    await tester.pumpAndSettle();
    expect(media.preparedMicrophone, isTrue);
    active = null;
    lastRecord = {..._bound, 'status': 'completed', 'end_reason': 'remote_bye'};
    for (var index = 0; index < 2; index++) {
      await tester.pump(const Duration(seconds: 2));
      await tester.pumpAndSettle();
    }
    expect(number, findsOneWidget);
    expect(find.text('对方已挂断'), findsOneWidget);
    expect(find.text('remote_bye'), findsNothing);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets('来电盖住短信详情，可接听、拒接或加入共享通话', (tester) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(360, 640);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.view.resetPhysicalSize);
    final media = _FakeMedia();
    final ringtoneActions = <String>[];
    const channel = MethodChannel('hideck/phone-audio');
    final messenger =
        TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      ringtoneActions.add(call.method);
      return null;
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    JsonObject? active;
    var rejected = 0;
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': false});
          case ('GET', '/api/phone/calls/active'):
            return _json({
              'calls': [?active],
            });
          case ('GET', '/api/sms/contacts'):
            return _json([
              {'iccid': 'test-sim', 'peer': '短信联系人'},
            ]);
          case ('GET', '/api/sms/thread'):
            expect(request.url.queryParameters['iccid'], 'test-sim');
            return _json([
              {'id': 1, 'type': 1, 'status': 1, 'content': '原来的短信页面'},
            ]);
          case ('GET', '/api/number-pools'):
            return _json({'number_pools': []});
          case ('GET', '/api/phone/contacts'):
            return _json({'contacts': []});
          case ('POST', '/api/phone/calls/decline/reject'):
            rejected++;
            active = null;
            return http.Response('', 204);
          case ('POST', '/api/phone/calls/answer/answer'):
            expect(request.headers['x-phone-lease'], 'lease-test');
            active = {
              ...active!,
              'status': 'connected',
              'media_id': 'media-test',
            };
            return _json(active!);
          case ('POST', '/api/phone/calls/shared/join'):
            expect(request.headers['x-phone-lease'], 'lease-test');
            expect(media.preparedMicrophone, isTrue);
            active = {
              ...active!,
              'status': 'connected',
              'media_id': 'media-test',
              'shared_guest': true,
              'shared_joined': true,
            };
            return _json(active!);
          case ('DELETE', '/api/phone/calls/answer'):
          case ('DELETE', '/api/phone/calls/shared'):
            active = null;
            return http.Response('', 204);
        }
        fail('Unexpected request ${request.method} ${request.url.path}');
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    );
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'username': 'member'},
          signOut: () async {},
          callMedia: media,
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('短信'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('短信联系人'));
    await tester.pumpAndSettle();
    expect(find.text('原来的短信页面'), findsOneWidget);

    Future<void> ring(String id) async {
      active = {
        'call_id': id,
        'direction': 'inbound',
        'status': 'ringing',
        'peer': _callee,
      };
      await tester.pump(const Duration(seconds: 2));
      await tester.pumpAndSettle();
      expect(find.text('来电'), findsOneWidget);
      expect(find.text(_callee), findsOneWidget);
      expect(find.text('原来的短信页面'), findsNothing);
      expect(find.text('拒接'), findsOneWidget);
      expect(find.text('接听'), findsOneWidget);
    }

    await ring('decline');
    await tester.tap(
      find.ancestor(
        of: find.text('拒接'),
        matching: find.bySubtype<FilledButton>(),
      ),
    );
    await tester.pumpAndSettle();
    expect(rejected, 1);
    expect(ringtoneActions, ['ring', 'stopRinging']);
    expect(media.preparedMicrophone, isFalse);
    expect(find.text('原来的短信页面'), findsOneWidget);

    await ring('canceled');
    active = null;
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(find.text('原来的短信页面'), findsOneWidget);

    await ring('answer');
    await tester.tap(
      find.ancestor(
        of: find.text('接听'),
        matching: find.bySubtype<FilledButton>(),
      ),
    );
    await tester.pumpAndSettle();
    expect(media.preparedMicrophone, isTrue);
    expect(find.text('已接通'), findsOneWidget);
    expect(find.text('来电'), findsNothing);
    expect(find.text(_callee), findsOneWidget);
    expect(ringtoneActions, [
      'ring',
      'stopRinging',
      'ring',
      'stopRinging',
      'ring',
      'stopRinging',
    ]);

    final outputButton = find.byKey(const Key('call-speaker'));
    await tester.tap(outputButton);
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('call-output-bluetooth')), findsNothing);
    await tester.tap(find.byKey(const Key('call-output-speaker')));
    await tester.pumpAndSettle();
    expect(media.output, CallAudioOutput.speaker);

    media.bluetooth = true;
    await tester.tap(outputButton);
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('call-output-bluetooth')));
    await tester.pumpAndSettle();
    expect(media.output, CallAudioOutput.bluetooth);

    await tester.tap(outputButton);
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('call-output-earpiece')));
    await tester.pumpAndSettle();
    expect(media.output, CallAudioOutput.earpiece);
    await tester.tap(find.byKey(const Key('call-hangup')));
    await tester.pumpAndSettle();
    expect(find.text('原来的短信页面'), findsOneWidget);

    await ring('shared');
    active = {...active!, 'status': 'joinable'};
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(find.text(_callee), findsOneWidget);
    expect(find.text('原来的短信页面'), findsNothing);
    expect(find.text('加入通话'), findsOneWidget);
    expect(find.text('拒接'), findsNothing);
    await tester.tap(
      find.ancestor(
        of: find.text('加入通话'),
        matching: find.bySubtype<FilledButton>(),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('共享通话中'), findsOneWidget);
    expect(find.text('离开通话'), findsOneWidget);
    await tester.tap(find.byKey(const Key('call-hangup')));
    await tester.pumpAndSettle();
    expect(find.text('原来的短信页面'), findsOneWidget);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  test('来电可在没有外呼授权时接听或直接拒接', () async {
    var ringing = true;
    var rejected = false;
    const pending = {
      'call_id': 'incoming-test',
      'direction': 'inbound',
      'status': 'ringing',
      'peer': _callee,
    };
    final api = HideckApi(
      client: MockClient((request) async {
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': false});
          case ('GET', '/api/phone/calls/active'):
            return _json({
              'calls': [if (ringing) pending],
            });
          case ('POST', '/api/phone/calls/incoming-test/reject'):
            expect(request.headers['x-phone-lease'], isNull);
            expect(jsonDecode(request.body), isEmpty);
            ringing = false;
            rejected = true;
            return http.Response('', 204);
          case ('POST', '/api/phone/calls/incoming-test/answer'):
            expect(request.headers['x-phone-lease'], 'lease-test');
            expect(jsonDecode(request.body), {'media_id': 'media-test'});
            ringing = false;
            return _json({
              ...pending,
              'status': 'connected',
              'media_id': 'media-test',
            });
        }
        fail('Unexpected request');
      }),
    );
    final media = _FakeMedia();
    final controller = DialController(api, media);
    addTearDown(api.dispose);
    addTearDown(controller.dispose);
    await controller.refreshAvailability();
    await controller.sync();
    expect(controller.incoming?.peer, _callee);
    await controller.reject(controller.incoming!);
    expect(rejected, true);
    expect(media.preparedMicrophone, false);
    await controller.sync();
    expect(controller.incoming, isNull);
    ringing = true;
    await controller.sync();
    await controller.answer(controller.incoming!);
    expect(media.preparedMicrophone, true);
    expect(controller.incoming, isNull);
    expect(controller.call?.status, 'connected');
  });

  test('普通用户双向呼叫只提交被叫号码、媒体标识和租约', () async {
    var dialCount = 0;
    final api = HideckApi(
      client: MockClient((request) async {
        expect(request.url.scheme, 'https');
        expect(request.url.origin, 'https://vo.hisky.app');
        expect(request.headers['authorization'], 'Bearer member-token');
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': true});
          case ('POST', '/api/phone/call-requests'):
            dialCount++;
            expect(request.headers['x-phone-lease'], 'lease-test');
            expect(jsonDecode(request.body), {
              'callee': _callee,
              'media_id': 'media-test',
            });
            return _json({'call': _bound}, 202);
          case ('GET', '/api/phone/calls/active'):
            return _json({
              'calls': [_bound],
            });
          case ('DELETE', '/api/phone/calls/call-test'):
            expect(request.headers['x-phone-lease'], 'lease-test');
            return http.Response('', 204);
        }
        fail('Unexpected endpoint ${request.method} ${request.url}');
      }),
    )..token = 'member-token';
    final media = _FakeMedia();
    final controller = DialController(api, media);
    addTearDown(api.dispose);
    addTearDown(controller.dispose);

    await controller.refreshAvailability();
    final first = controller.dial('+1 (555) 123-0000');
    await controller.dial(_callee);
    await first;
    expect(dialCount, 1);
    expect(media.preparedMicrophone, true);
    expect(controller.call?.status, 'connected');
    await controller.sync();
    expect(controller.packetCounts.sent, 50);
    expect(controller.packetCounts.received, 68);
    await controller.hangup();
    expect(controller.phase, DialPhase.idle);
    expect(media.closeCount, 1);
  });

  test('拨号响应异常后查询活动通话并接回原请求', () async {
    var attempted = 0;
    final api = HideckApi(
      client: MockClient((request) async {
        switch (request.url.path) {
          case '/api/phone/dispatch-status':
            return _json({'authorized': true});
          case '/api/phone/call-requests':
            attempted++;
            return _json({'message': 'upstream timeout'}, 504);
          case '/api/phone/calls/active':
            return _json({
              'calls': [_bound],
            });
        }
        fail('Unexpected endpoint ${request.url}');
      }),
    );
    final media = _FakeMedia();
    final controller = DialController(api, media);
    addTearDown(api.dispose);
    addTearDown(controller.dispose);
    await controller.refreshAvailability();
    await controller.dial(_callee);
    expect(controller.phase, DialPhase.active);
    expect(controller.call?.id, 'call-test');
    expect(attempted, 1);
    expect(media.closeCount, 0);
  });

  test('电话事件按 SSE 数据和恢复游标解析', () async {
    final api = HideckApi(
      eventClient: () => MockClient((request) async {
        expect(request.url.queryParameters['after_id'], '12');
        expect(request.headers['last-event-id'], '12');
        expect(request.headers['authorization'], 'Bearer token');
        return http.Response(
          ': heartbeat\n\nid: 13\ndata: ${jsonEncode({'id': 13, 'call': _bound})}\n\n',
          200,
          headers: {'content-type': 'text/event-stream'},
        );
      }),
    )..token = 'token';
    addTearDown(api.dispose);
    final events = await api.phoneEvents(12).toList();
    expect(events.single.id, 13);
    expect(events.single.call.status, 'connected');
  });
}
