import 'dart:convert';

import 'package:flutter/widgets.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

void main() {
  testWidgets('普通用户登录后可以看到自动选线和我的', (tester) async {
    FlutterSecureStorage.setMockInitialValues({});
    final api = HideckApi(
      client: MockClient((request) async {
        final Object response;
        switch (request.url.path) {
          case '/api/auth/login':
            expect(jsonDecode(request.body), {
              'username': 'member',
              'password': 'local-test-value',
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
    expect(tester.widget<WidgetsApp>(find.byType(WidgetsApp)).title, 'sky-card');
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
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();
  });
}
