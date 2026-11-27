import 'dart:convert';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

http.Response _json(Object value) => http.Response(
  jsonEncode(value),
  200,
  headers: {'content-type': 'application/json; charset=utf-8'},
);

void main() {
  testWidgets('电话本可手动添加，也可保存通话记录中的号码', (tester) async {
    tester.view.devicePixelRatio = 1;
    tester.view.physicalSize = const Size(360, 640);
    addTearDown(tester.view.resetDevicePixelRatio);
    addTearDown(tester.view.resetPhysicalSize);
    const manual = '+15551230000';
    const history = '07123456789';
    const canonical = '+447123456789';
    final contacts = <JsonObject>[];
    final api = HideckApi(
      client: MockClient((request) async {
        expect(request.headers['authorization'], 'Bearer contact-session');
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            return _json({'authorized': true});
          case ('GET', '/api/phone/calls/active'):
            return _json({'calls': []});
          case ('GET', '/api/phone/contacts'):
            return _json({'contacts': contacts});
          case ('PUT', '/api/phone/contacts'):
            final data = object(jsonDecode(request.body));
            expect(
              data,
              contacts.isEmpty
                  ? {'name': '手动联系人', 'number': manual}
                  : {'name': '通话联系人', 'number': history, 'device_id': 'wwan3'},
            );
            final saved = {
              'name': data['name'],
              'number': contacts.isEmpty ? manual : canonical,
            };
            contacts.add(saved);
            return _json(saved);
          case ('GET', '/api/phone/history'):
            return _json({
              'records': [
                {
                  'call_id': 'history-test',
                  'direction': 'inbound',
                  'peer': history,
                  'device_id': 'wwan3',
                  'status': 'completed',
                },
              ],
            });
          case ('GET', '/api/phone/lookup'):
            expect(request.url.queryParameters, {
              'number': history,
              'device_id': 'wwan3',
            });
            return _json({'number': canonical});
        }
        fail('Unexpected request ${request.method} ${request.url.path}');
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': ready\n\n', 200)),
    )..token = 'contact-session';
    addTearDown(api.dispose);
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'username': 'member'},
          signOut: () async {},
        ),
      ),
    );
    await tester.pumpAndSettle();

    const nameField = Key('contact-name');
    const numberField = Key('contact-number');
    const dialField = Key('callee');
    await tester.tap(find.text('电话本'));
    await tester.pumpAndSettle();
    expect(find.text('暂无联系人'), findsOneWidget);
    await tester.tap(find.text('添加联系人'));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(nameField), '  手动联系人  ');
    await tester.enterText(find.byKey(numberField), manual);
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(find.text('手动联系人'), findsOneWidget);
    expect(find.text(manual), findsOneWidget);

    await tester.tap(find.text('通话记录'));
    await tester.pumpAndSettle();
    await tester.tap(find.byTooltip('通话操作'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('添加到电话本'));
    await tester.pumpAndSettle();
    expect(
      tester.widget<TextFormField>(find.byKey(numberField)).controller!.text,
      history,
    );
    await tester.enterText(find.byKey(nameField), '通话联系人');
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(contacts, hasLength(2));
    await tester.tap(find.text('电话本'));
    await tester.pumpAndSettle();
    expect(find.text('通话联系人'), findsOneWidget);
    expect(find.text(canonical), findsOneWidget);
    await tester.tap(
      find.descendant(
        of: find.widgetWithText(ListTile, '通话联系人'),
        matching: find.byTooltip('填入拨号盘'),
      ),
    );
    await tester.pumpAndSettle();
    expect(
      tester.widget<TextField>(find.byKey(dialField)).controller!.text,
      canonical,
    );
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
