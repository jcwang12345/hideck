// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

void main() {
  testWidgets('searching by device refreshes owned history from page one', (
    tester,
  ) async {
    final queries = <Map<String, String>>[];
    final api = HideckApi(
      client: MockClient((request) async {
        switch (request.url.path) {
          case '/api/call-records/filters':
            return http.Response(
              '{"resources":{"device":[{"value":"wwan2","label":"wwan2"}]},"pools":[],"callers":[]}',
              200,
            );
          case '/api/phone/history':
            queries.add(request.url.queryParameters);
            return http.Response('{"records":[],"has_more":false}', 200);
          default:
            throw StateError('Unexpected request ${request.url.path}');
        }
      }),
    );
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallHistoryTab(api: api, onNumber: (_) {}),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(queries.single['offset'], '0');
    await tester.tap(find.text('筛选'));
    await tester.pumpAndSettle();
    await tester.tap(find.byType(DropdownButton<String>).at(1));
    await tester.pumpAndSettle();
    await tester.tap(find.text('wwan2').last);
    await tester.pumpAndSettle();
    await tester.tap(find.text('查询'));
    await tester.pumpAndSettle();
    expect(queries.last, containsPair('resource_type', 'device'));
    expect(queries.last, containsPair('resource_id', 'wwan2'));
    expect(queries.last, containsPair('offset', '0'));
    expect(find.text('没有符合条件的通话'), findsOneWidget);
  });
}
