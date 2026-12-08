import 'dart:async';
import 'dart:convert';

import 'package:flutter/services.dart';
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

class _UnavailableSessionStorage extends FlutterSecureStorage {
  @override
  Future<void> write({
    required String key,
    required String? value,
    AppleOptions? iOptions,
    AndroidOptions? aOptions,
    LinuxOptions? lOptions,
    WebOptions? webOptions,
    AppleOptions? mOptions,
    WindowsOptions? wOptions,
  }) async => throw PlatformException(code: 'keystore_unavailable');
}

void main() {
  testWidgets('手机安全存储不可用时仍可使用已通过认证的会话', (tester) async {
    FlutterSecureStorage.setMockInitialValues({});
    final api = HideckApi(
      client: MockClient((request) async {
        final response = switch (request.url.path) {
          '/api/auth/login' => {
            'token': 'test-session',
            'user': {'username': 'member', 'role': 'member'},
            'credential': {'change_required': false},
          },
          '/api/phone/dispatch-status' => {'authorized': true},
          '/api/phone/calls/active' => {'calls': []},
          _ => fail('Unexpected endpoint ${request.url}'),
        };
        return http.Response(jsonEncode(response), 200);
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': test\n\n', 200)),
    );
    await tester.pumpWidget(
      HideckApp(api: api, storage: _UnavailableSessionStorage()),
    );
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('username')), 'member');
    await tester.enterText(
      find.byKey(const Key('password')),
      'local-test-value',
    );
    await tester.tap(find.byKey(const Key('login')));
    await tester.pumpAndSettle();
    expect(find.text('线路自动分配'), findsOneWidget);
    expect(api.token, 'test-session');
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();
  });

  testWidgets('普通用户登录后可以看到自动选线和我的', (tester) async {
    FlutterSecureStorage.setMockInitialValues({});
    var sessionReplaced = false;
    final api = HideckApi(
      client: MockClient((request) async {
        final Object response;
        switch (request.url.path) {
          case '/api/auth/login':
            expect(jsonDecode(request.body), {
              'username': 'member',
              'password': 'local-test-value',
              'client_type': 'app',
            });
            response = {
              'token': 'test-session',
              'user': {'username': 'member', 'role': 'member'},
              'credential': {'change_required': false},
            };
          case '/api/phone/dispatch-status':
            expect(request.headers['authorization'], 'Bearer test-session');
            response = {'authorized': true};
          case '/api/phone/calls/active':
            if (sessionReplaced) {
              return http.Response('{"code":"unauthorized"}', 401);
            }
            response = {'calls': []};
          default:
            fail('Unexpected endpoint ${request.url}');
        }
        return http.Response(jsonEncode(response), 200);
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': connected\n\n', 200)),
    );
    await tester.pumpWidget(HideckApp(api: api));
    await tester.pumpAndSettle();
    expect(
      tester.widget<WidgetsApp>(find.byType(WidgetsApp)).title,
      'sky-card',
    );
    expect(find.text('登录 sky-card'), findsOneWidget);
    await tester.enterText(find.byKey(const Key('username')), 'member');
    await tester.enterText(
      find.byKey(const Key('password')),
      'local-test-value',
    );
    await tester.tap(find.byKey(const Key('login')));
    await tester.pumpAndSettle();
    expect(find.text('线路自动分配'), findsOneWidget);
    expect(find.text('我的'), findsOneWidget);
    expect(find.byKey(const Key('dial-two-way')), findsOneWidget);
    sessionReplaced = true;
    await tester.pump(const Duration(seconds: 2));
    await tester.pumpAndSettle();
    expect(find.text('登录 sky-card'), findsOneWidget);
    expect(find.text('登录已过期，请重新登录'), findsOneWidget);
    expect(api.token, isEmpty);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();
  });

  testWidgets('账户页保存昵称，改密期间旧会话请求不会把当前 App 踢下线', (tester) async {
    const storage = FlutterSecureStorage();
    FlutterSecureStorage.setMockInitialValues({});
    final passwordResponse = Completer<http.Response>();
    var changing = false;
    const user = {
      'id': 'u1',
      'username': 'member',
      'role': 'member',
      'nickname': '小林',
    };
    http.Response jsonResponse(Object value) => http.Response(
      jsonEncode(value),
      200,
      headers: {'content-type': 'application/json; charset=utf-8'},
    );
    final api = HideckApi(
      client: MockClient((request) async {
        final session = request.headers['authorization'];
        switch ((request.method, request.url.path)) {
          case ('POST', '/api/auth/login'):
            return jsonResponse({
              'token': 'original',
              'user': user,
              'credential': {'change_required': false},
            });
          case ('PATCH', '/api/auth/me'):
            expect(session, 'Bearer original');
            expect(jsonDecode(request.body), {'nickname': '新昵称'});
            return jsonResponse({
              'user': {...user, 'nickname': '新昵称'},
            });
          case ('POST', '/api/settings/password'):
            expect(session, 'Bearer original');
            expect(jsonDecode(request.body), {
              'old_password': 'CurrentTest7!',
              'new_password': 'NextTestValue8!',
              'confirm_password': 'NextTestValue8!',
            });
            changing = true;
            return passwordResponse.future;
          case ('GET', '/api/phone/dispatch-status'):
            return http.Response('{"authorized":true}', 200);
          case ('GET', '/api/phone/calls/active'):
            if (changing && session == 'Bearer original') {
              return http.Response('{"code":"unauthorized"}', 401);
            }
            return http.Response('{"calls":[]}', 200);
        }
        fail('Unexpected endpoint ${request.url}');
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    );
    await tester.pumpWidget(HideckApp(api: api, storage: storage));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('username')), 'member');
    await tester.enterText(find.byKey(const Key('password')), 'CurrentTest7!');
    await tester.tap(find.byKey(const Key('login')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('我的'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('账户信息'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('昵称'));
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField), '新昵称');
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(find.text('新昵称'), findsOneWidget);

    await tester.tap(find.text('修改密码'));
    await tester.pumpAndSettle();
    for (final (index, value) in [
      'CurrentTest7!',
      'NextTestValue8!',
      'NextTestValue8!',
    ].indexed) {
      await tester.enterText(find.byType(TextField).at(index), value);
    }
    await tester.tap(find.text('保存'));
    await tester.pump(const Duration(seconds: 2));
    expect(changing, isTrue);
    expect(find.text('登录 sky-card'), findsNothing);
    passwordResponse.complete(
      jsonResponse({
        'token': 'rotated',
        'user': {...user, 'nickname': '新昵称'},
      }),
    );
    await tester.pumpAndSettle();
    expect(api.token, 'rotated');
    expect(find.text('保存'), findsNothing);
    expect(find.text('账户信息'), findsOneWidget);
    expect(await storage.read(key: 'hideck-dev-session'), 'rotated');
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();
  });
}
