import 'dart:convert';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/api.dart';
import 'package:hideck_mobile/call_media.dart';
import 'package:hideck_mobile/phone_audio.dart';
import 'package:hideck_mobile/call_tasks.dart';
import 'package:hideck_mobile/main.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

class _TaskTestMedia implements CallMedia {
  @override
  Future<MediaTicket> prepare({required bool microphone}) async =>
      const MediaTicket('test-media', 'test-lease', 'test-answer');

  @override
  Future<MediaPackets> packets() async => const MediaPackets();

  @override
  Future<void> close() async {}

  @override
  void mute(bool enabled) {}

  @override
  Future<CallAudioState> audioOutputs() async => (
    available: const [CallAudioOutput.earpiece, CallAudioOutput.speaker],
    current: CallAudioOutput.earpiece,
  );

  @override
  Future<void> selectOutput(CallAudioOutput output) async {}
}

void main() {
  testWidgets('一键按序跳过未接和挂断，接通后暂停，备注保存并可继续', (tester) async {
    final dialed = <String>[];
    final tasks = [
      for (var i = 1; i <= 4; i++)
        <String, dynamic>{
          'id': '$i',
          'external_id': '任务$i',
          'phone': '+1202555010$i',
        },
    ];
    final api = HideckApi(
      client: MockClient((request) async {
        Object? body;
        switch ((request.method, request.url.path)) {
          case ('GET', '/api/phone/dispatch-status'):
            body = {'authorized': true};
          case ('GET', '/api/phone/calls/active'):
            body = {'calls': []};
          case ('GET', '/api/call-tasks'):
            final pending = request.url.queryParameters['status'] == 'pending';
            body = {
              'items': tasks
                  .where((task) => !pending || task['attempted_at'] == null)
                  .toList(),
            };
          case ('PATCH', '/api/call-tasks/3/note'):
            tasks[2]['note'] = jsonDecode(request.body)['note'];
            body = {'note': tasks[2]['note']};
          case ('POST', '/api/phone/call-requests'):
            final payload = jsonDecode(request.body);
            expect(payload['call_task_sequence'], true);
            final task = tasks.firstWhere((row) => row['attempted_at'] == null);
            expect(payload['call_task_item_id'], task['id']);
            expect(payload['callee'], task['phone']);
            final id = task['id'] as String;
            dialed.add(id);
            task['attempted_at'] = '2026-12-05T01:00:00Z';
            task['result'] = switch (id) {
              '1' => 'no_answer',
              '2' => 'hung_up',
              _ => 'answered',
            };
            body = {
              'call': {
                'call_id': 'test-$id',
                'media_id': 'test-media',
                'direction': 'outbound',
                'peer': task['phone'],
                'status': id == '1' || id == '2' ? 'failed' : 'completed',
                if (id == '1') 'outcome_kind': 'no_answer',
                if (id == '2') 'end_reason': 'remote_bye',
                if (id == '3' || id == '4')
                  'answered_at': '2026-12-05T01:00:01Z',
              },
            };
          default:
            fail('Unexpected endpoint ${request.method} ${request.url}');
        }
        return http.Response(
          jsonEncode(body),
          200,
          headers: {'content-type': 'application/json; charset=utf-8'},
        );
      }),
      eventClient: () =>
          MockClient((_) async => http.Response(': test\n\n', 200)),
    );
    await tester.pumpWidget(
      MaterialApp(
        home: MemberHome(
          api: api,
          user: const {'id': 'test-user'},
          signOut: () async {},
          callMedia: _TaskTestMedia(),
        ),
      ),
    );
    await tester.pumpAndSettle();
    await tester.tap(find.text('我的'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('查看呼叫任务'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('一键呼叫'));
    await tester.pumpAndSettle();
    for (var i = 0; i < 4; i++) {
      await tester.pump(const Duration(seconds: 1));
      await tester.pumpAndSettle();
    }
    expect(dialed, ['1', '2', '3']);
    expect(find.text('任务1 · 无人接听'), findsOneWidget);
    expect(find.text('任务2 · 已挂断'), findsOneWidget);
    expect(find.text('任务3 · 已接通'), findsOneWidget);
    await tester.tap(find.byTooltip('编辑备注').at(2));
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextFormField), '已确认回访时间');
    await tester.tap(find.text('保存'));
    await tester.pumpAndSettle();
    expect(find.textContaining('已确认回访时间'), findsOneWidget);
    await tester.tap(find.text('一键呼叫'));
    await tester.pumpAndSettle();
    expect(dialed, ['1', '2', '3', '4']);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pump();
  });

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
