import 'dart:convert';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/call_tasks.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

void main() {
  testWidgets('lists pending and called items and dials the selected task', (
    tester,
  ) async {
    final dialed = <String>[];
    final api = HideckApi(
      client: MockClient((request) async {
        expect(request.url.path, '/api/call-tasks');
        expect(
          request.url.queryParameters['date'],
          matches(r'^\d{4}-\d{2}-\d{2}$'),
        );
        return http.Response(
          jsonEncode({
            'items': [
              {
                'id': 'first',
                'external_id': 'case-01',
                'phone': '+12025550123',
                if (dialed.isNotEmpty) 'attempted_at': '2026-12-01T03:00:00Z',
              },
              {
                'id': 'second',
                'external_id': 'case-02',
                'phone': '+12025550124',
                'attempted_at': '2026-12-01T01:00:00Z',
              },
            ],
          }),
          200,
        );
      }),
    );
    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: CallTasksTab(
            api: api,
            onDial: (id, phone) async => dialed.add('$id $phone'),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();
    expect(find.text('case-01 · 待呼叫'), findsOneWidget);
    expect(find.text('case-02 · 已呼叫'), findsOneWidget);
    await tester.tap(find.text('+12025550123'));
    await tester.pumpAndSettle();
    expect(dialed, ['first +12025550123']);
    expect(find.text('case-01 · 已呼叫'), findsOneWidget);
  });
}
