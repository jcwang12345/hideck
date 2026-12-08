import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:http/http.dart' as http;

typedef JsonObject = Map<String, dynamic>;

JsonObject object(dynamic value) {
  if (value is JsonObject) return value;
  throw const FormatException('服务器响应格式异常');
}

List<JsonObject> objects(dynamic value) => value == null
    ? const []
    : (value as List<dynamic>).map(object).toList(growable: false);

String textOf(JsonObject data, String key) => data[key]?.toString() ?? '';

class ApiError implements Exception {
  const ApiError(this.status, this.code, this.message);

  final int status;
  final String code;
  final String message;

  @override
  String toString() => message;
}

class ApiTransportError implements Exception {
  const ApiTransportError(this.message);

  final String message;

  @override
  String toString() => message;
}

class MediaTicket {
  const MediaTicket(this.id, this.lease, this.answer);

  factory MediaTicket.fromJson(JsonObject data) {
    final ticket = MediaTicket(
      textOf(data, 'media_id'),
      textOf(data, 'lease'),
      textOf(data, 'sdp'),
    );
    if (ticket.id.isEmpty || ticket.lease.isEmpty || ticket.answer.isEmpty) {
      throw const FormatException('媒体应答缺少必要字段');
    }
    return ticket;
  }

  final String id;
  final String lease;
  final String answer;
}

class PhoneCall {
  PhoneCall.fromJson(JsonObject data)
    : id = textOf(data, 'call_id'),
      deviceId = textOf(data, 'device_id'),
      mediaId = textOf(data, 'media_id'),
      taskItemID = textOf(data, 'call_task_item_id'),
      peer = textOf(data, 'peer'),
      sourceNumber = textOf(data, 'source_number'),
      direction = textOf(data, 'direction'),
      status = textOf(data, 'status'),
      sharedGuest = data['shared_guest'] == true,
      sharedJoined = data['shared_joined'] == true,
      endReason = textOf(data, 'end_reason'),
      outcomeKind = textOf(data, 'outcome_kind'),
      sipCode = (data['sip_code'] as num?)?.toInt(),
      recordingName = textOf(data, 'recording_name').trim(),
      recordingError = textOf(data, 'recording_error').trim(),
      startedAt = DateTime.tryParse(textOf(data, 'started_at')),
      answeredAt = DateTime.tryParse(textOf(data, 'answered_at')),
      durationSeconds = (data['duration_seconds'] as num?)?.toInt(),
      billing = data['billing'] is JsonObject
          ? CallBilling.fromJson(object(data['billing']))
          : null,
      readOnly = data['read_only'] == true;

  final String id;
  final String deviceId;
  final String mediaId;
  final String taskItemID;
  final String peer;
  final String sourceNumber;
  final String direction;
  final String status;
  final String endReason;
  final String outcomeKind;
  final int? sipCode;
  final String recordingName;
  final String recordingError;
  final DateTime? startedAt;
  final DateTime? answeredAt;
  final int? durationSeconds;
  final CallBilling? billing;
  final bool readOnly;
  final bool sharedGuest;
  final bool sharedJoined;
  bool get canJoin => status == 'joinable';

  bool get isIncoming =>
      direction == 'inbound' &&
      mediaId.isEmpty &&
      (status == 'ringing' || status == 'waiting' || canJoin);

  bool get isActive => const {
    'calling',
    'ringing',
    'waiting',
    'connected',
    'held',
  }.contains(status);
}

class CallBilling {
  CallBilling.fromJson(JsonObject data)
    : plan = textOf(data, 'plan_name'),
      billedSeconds = (data['billed_seconds'] as num?)?.toInt() ?? 0,
      chargeCents = (data['charge_cents'] as num?)?.toInt() ?? 0,
      finalized = textOf(data, 'ended_at').isNotEmpty;

  final String plan;
  final int billedSeconds;
  final int chargeCents;
  final bool finalized;
}

class BoundDialLine {
  BoundDialLine.fromJson(JsonObject data)
    : id = textOf(data, 'id'),
      number = textOf(data, 'number'),
      label = textOf(data, 'label');

  final String id;
  final String number;
  final String label;

  String get display => label.isEmpty ? number : '$number · $label';
}

class DispatchAccess {
  DispatchAccess.fromJson(JsonObject data)
    : authorized = data['authorized'] == true,
      managed = data['managed'] == true,
      countryRouting = data['country_routing'] == true,
      dialCountries = objects(
        data['dial_countries'],
      ).map(DialCountry.fromJson).toList(growable: false),
      nextNumberID = data['next_number_id'] as String?,
      lines = objects(data['lines'])
          .map(BoundDialLine.fromJson)
          .where((line) => line.id.isNotEmpty && line.number.isNotEmpty)
          .toList(growable: false);

  final bool authorized;
  final bool managed;
  final bool countryRouting;
  final List<DialCountry> dialCountries;
  final String? nextNumberID;
  final List<BoundDialLine> lines;
}

class DialCountry {
  DialCountry.fromJson(JsonObject data)
    : region = textOf(data, 'region'),
      name = textOf(data, 'name'),
      callingCode = (data['calling_code'] as num?)?.toInt() ?? 0;

  final String region;
  final String name;
  final int callingCode;
}

class PhoneContact {
  PhoneContact.fromJson(JsonObject data)
    : number = textOf(data, 'number'),
      name = textOf(data, 'name'),
      note = textOf(data, 'note');

  final String number;
  final String name;
  final String note;
}

class SmsSender {
  const SmsSender(this.poolId, this.id, this.number, this.available);

  final String poolId;
  final String id;
  final String number;
  final bool available;
}

enum SmsSubmission { submitted, uncertain, queued }

typedef SmsSendResult = ({
  SmsSubmission status,
  String destination,
  String notice,
});

class PhoneEvent {
  const PhoneEvent(this.id, this.call);

  final int id;
  final PhoneCall call;
}

class HideckApi {
  HideckApi({http.Client? client, http.Client Function()? eventClient})
    : _client = client ?? http.Client(),
      _eventClient = eventClient ?? http.Client.new;

  static const server = 'https://vo.hisky.app';
  final http.Client _client;
  final http.Client Function() _eventClient;
  String token = '';
  String? _rotatingSession;
  VoidCallback? onUnauthorized;

  void _rejectSession(String session) {
    if (session == token && session != _rotatingSession) onUnauthorized?.call();
  }

  Uri _uri(String path, [Map<String, String>? query]) =>
      Uri.parse('$server/api$path').replace(queryParameters: query);

  Map<String, String> _headers({String? lease}) => {
    'Accept': 'application/json',
    if (token.isNotEmpty) 'Authorization': 'Bearer $token',
    if (lease != null && lease.isNotEmpty) 'X-Phone-Lease': lease,
  };

  Future<dynamic> _request(
    String method,
    String path, {
    JsonObject? body,
    Map<String, String>? query,
    String? lease,
    Duration timeout = const Duration(seconds: 12),
  }) async {
    final session = token;
    final request = http.Request(method, _uri(path, query))
      ..followRedirects = false
      ..headers.addAll(_headers(lease: lease));
    if (body != null) {
      request.headers['Content-Type'] = 'application/json; charset=utf-8';
      request.body = jsonEncode(body);
    }
    final http.Response response;
    try {
      response = await _client
          .send(request)
          .then(http.Response.fromStream)
          .timeout(timeout);
    } on TimeoutException {
      throw const ApiTransportError('连接服务超时');
    } on http.ClientException {
      throw const ApiTransportError('无法连接服务，请检查网络');
    }
    dynamic data;
    if (response.bodyBytes.isNotEmpty) {
      try {
        data = jsonDecode(utf8.decode(response.bodyBytes));
      } on FormatException {
        if (response.statusCode < 300) {
          throw const ApiTransportError('服务器返回的响应格式异常，请稍后重试');
        }
      }
    }
    if (response.statusCode >= 200 && response.statusCode < 300) return data;
    final info = data is JsonObject ? data : <String, dynamic>{};
    final code = textOf(info, 'code');
    if (response.statusCode == 401 &&
        (path != '/settings/password' || method != 'POST') &&
        path != '/auth/login' &&
        code != 'invalid_password') {
      _rejectSession(session);
    }
    final message = textOf(info, 'message');
    throw ApiError(
      response.statusCode,
      code,
      message.isEmpty || message.length > 180
          ? '请求失败（HTTP ${response.statusCode}）'
          : message,
    );
  }

  Future<JsonObject> login(String user, String password) async => object(
    await _request(
      'POST',
      '/auth/login',
      body: {'username': user, 'password': password, 'client_type': 'app'},
    ),
  );

  Future<JsonObject> currentUser() async =>
      object(object(await _request('GET', '/auth/me'))['user']);

  Future<JsonObject> updateNickname(String nickname) async => object(
    object(
      await _request('PATCH', '/auth/me', body: {'nickname': nickname}),
    )['user'],
  );

  Future<JsonObject> changePassword(String oldPassword, String password) async {
    final session = token;
    _rotatingSession = session;
    try {
      final response = object(
        await _request(
          'POST',
          '/settings/password',
          body: {
            'old_password': oldPassword,
            'new_password': password,
            'confirm_password': password,
          },
        ),
      );
      final replacement = textOf(response, 'token');
      if (token != session || replacement.isEmpty) {
        throw StateError('请使用新密码重新登录');
      }
      token = replacement;
      return response;
    } on ApiError catch (error) {
      if (error.status == 401 &&
          error.code != 'invalid_password' &&
          session == token) {
        onUnauthorized?.call();
      }
      rethrow;
    } finally {
      _rotatingSession = null;
    }
  }

  Future<void> logout() async => _request('POST', '/auth/logout');

  Future<DispatchAccess> dispatchAccess() async => DispatchAccess.fromJson(
    object(await _request('GET', '/phone/dispatch-status')),
  );

  Future<MediaTicket> createMedia(String offer) async => MediaTicket.fromJson(
    object(await _request('POST', '/phone/media', body: {'sdp': offer})),
  );

  Future<void> releaseMedia(MediaTicket media) async => _request(
    'DELETE',
    '/phone/media/${Uri.encodeComponent(media.id)}',
    lease: media.lease,
  );

  Future<PhoneCall> dial(
    String callee,
    MediaTicket media, {
    String numberId = '',
    String destinationRegion = '',
    String taskItemID = '',
    bool taskSequence = false,
  }) async {
    final data = object(
      await _request(
        'POST',
        '/phone/call-requests',
        body: {
          'callee': callee,
          'media_id': media.id,
          if (numberId.isNotEmpty) 'number_id': numberId,
          if (destinationRegion.isNotEmpty)
            'destination_region': destinationRegion,
          if (taskItemID.isNotEmpty) 'call_task_item_id': taskItemID,
          if (taskSequence) 'call_task_sequence': true,
        },
        lease: media.lease,
        timeout: const Duration(seconds: 50),
      ),
    );
    final call = PhoneCall.fromJson(object(data['call']));
    if (call.id.isEmpty) throw const FormatException('服务器未返回通话标识');
    return call;
  }

  Future<List<PhoneCall>> activeCalls([String? lease]) async => objects(
    object(await _request('GET', '/phone/calls/active', lease: lease))['calls'],
  ).map(PhoneCall.fromJson).toList(growable: false);

  Future<PhoneCall> answer(
    PhoneCall call,
    MediaTicket media,
  ) async => PhoneCall.fromJson(
    object(
      await _request(
        'POST',
        '/phone/calls/${Uri.encodeComponent(call.id)}/${call.canJoin ? 'join' : 'answer'}',
        body: {'media_id': media.id},
        lease: media.lease,
      ),
    ),
  );

  Future<void> reject(PhoneCall call) async => _request(
    'POST',
    '/phone/calls/${Uri.encodeComponent(call.id)}/reject',
    body: {},
  );

  Future<List<PhoneCall>> history() async => objects(
    object(
      await _request('GET', '/phone/history', query: {'limit': '50'}),
    )['records'],
  ).map(PhoneCall.fromJson).toList(growable: false);

  Future<({List<PhoneCall> records, bool hasMore})> historyPage(
    Map<String, String> filters, {
    required int offset,
  }) async {
    final data = object(
      await _request(
        'GET',
        '/phone/history',
        query: {...filters, 'limit': '50', 'offset': '$offset'},
      ),
    );
    return (
      records: objects(
        data['records'],
      ).map(PhoneCall.fromJson).toList(growable: false),
      hasMore: data['has_more'] == true,
    );
  }

  Future<JsonObject> historyFilterOptions() async =>
      object(await _request('GET', '/call-records/filters'));

  Future<({List<JsonObject> items, bool more})> callTasks(
    String date,
    String status,
    int offset,
  ) async {
    final response = object(
      await _request(
        'GET',
        '/call-tasks',
        query: {
          'date': date,
          'offset': '$offset',
          if (status.isNotEmpty) 'status': status,
        },
      ),
    );
    return (
      items: objects(response['items']),
      more: response['has_more'] == true,
    );
  }

  Future<void> updateCallTaskNote(String id, String note) async => _request(
    'PATCH',
    '/call-tasks/${Uri.encodeComponent(id)}/note',
    body: {'note': note},
  );

  Future<List<PhoneContact>> phoneContacts() async => objects(
    object(await _request('GET', '/phone/contacts'))['contacts'],
  ).map(PhoneContact.fromJson).toList(growable: false);

  Future<PhoneContact> lookupContact(String number, String deviceId) async =>
      PhoneContact.fromJson(
        object(
          await _request(
            'GET',
            '/phone/lookup',
            query: {
              'number': number,
              if (deviceId.isNotEmpty) 'device_id': deviceId,
            },
          ),
        ),
      );

  Future<void> saveContact({
    required String name,
    required String number,
    String deviceId = '',
    String? note,
  }) async => _request(
    'PUT',
    '/phone/contacts',
    body: {
      'name': name,
      'number': number,
      if (deviceId.isNotEmpty) 'device_id': deviceId,
      'note': ?note,
    },
  );

  Future<void> downloadRecording(
    String name,
    File output, {
    required Future<void> canceled,
  }) async {
    if (!RegExp(r'^call_[a-zA-Z0-9_.-]*\.[mM][pP]3$').hasMatch(name)) {
      throw const FormatException('录音文件名无效');
    }
    final session = token;
    final abort = Completer<void>();
    unawaited(
      canceled.then((_) {
        if (!abort.isCompleted) abort.complete();
      }),
    );
    final request =
        http.AbortableRequest(
            'GET',
            _uri('/phone/recordings/${Uri.encodeComponent(name)}'),
            abortTrigger: abort.future,
          )
          ..followRedirects = false
          ..headers.addAll({..._headers(), 'Accept': 'audio/mpeg'});
    const wait = Duration(seconds: 20);
    try {
      final response = await _client.send(request).timeout(wait);
      if (response.statusCode != 200) {
        await response.stream.listen(null).cancel();
        if (response.statusCode == 401) {
          _rejectSession(session);
        }
        final message = switch (response.statusCode) {
          401 => '登录已过期，请重新登录',
          403 => '当前账号无权播放这条录音',
          404 => '录音文件已不可用',
          _ => '录音加载失败（HTTP ${response.statusCode}）',
        };
        throw ApiError(response.statusCode, 'phone_recording', message);
      }
      if (response.headers['content-type']?.split(';').first.trim() !=
          'audio/mpeg') {
        await response.stream.listen(null).cancel();
        throw const FormatException('服务器未返回有效的录音文件');
      }
      final sink = output.openWrite();
      try {
        await sink.addStream(response.stream.timeout(wait));
      } finally {
        await sink.close();
      }
    } on TimeoutException {
      throw const ApiTransportError('加载录音超时，请重试');
    } on http.ClientException {
      throw const ApiTransportError('无法加载录音，请检查网络');
    } finally {
      if (!abort.isCompleted) abort.complete();
    }
  }

  Future<void> hangup(PhoneCall call, MediaTicket media) async => _request(
    'DELETE',
    '/phone/calls/${Uri.encodeComponent(call.id)}',
    lease: media.lease,
  );

  Future<void> dtmf(PhoneCall call, MediaTicket media, String digit) async =>
      _request(
        'POST',
        '/phone/calls/${Uri.encodeComponent(call.id)}/dtmf',
        body: {'digit': digit},
        lease: media.lease,
      );

  Future<List<JsonObject>> smsContacts() async =>
      objects(await _request('GET', '/sms/contacts', query: {'limit': '50'}));

  Future<List<SmsSender>> smsSenders() async {
    final pools = objects(
      object(await _request('GET', '/number-pools'))['number_pools'],
    );
    final senders = <String, SmsSender>{};
    for (final pool in pools) {
      final poolId = textOf(pool, 'id');
      if (poolId.isEmpty || pool['enabled'] != true) continue;
      for (final member in objects(pool['members'])) {
        if (member['enabled'] != true || member['number'] is! JsonObject) {
          continue;
        }
        final number = object(member['number']);
        final id = textOf(number, 'id');
        final e164 = textOf(number, 'e164');
        if (id.isEmpty || e164.isEmpty) continue;
        final status = textOf(number, 'status').trim().toLowerCase();
        final profile = member['profile'];
        final available =
            profile is JsonObject &&
            profile['present'] == true &&
            profile['active'] == true &&
            member['card'] is JsonObject &&
            status != 'disabled' &&
            status != 'suspended';
        final existing = senders[id];
        if (existing == null || (!existing.available && available)) {
          senders[id] = SmsSender(poolId, id, e164, available);
        }
      }
    }
    return senders.values.toList()
      ..sort((a, b) => a.number.compareTo(b.number));
  }

  Future<List<JsonObject>> smsThread(String iccid, String peer) async =>
      objects(
        await _request(
          'GET',
          '/sms/thread',
          query: {'iccid': iccid, 'peer': peer, 'limit': '50'},
        ),
      );

  Future<void> markSmsRead(String iccid, String peer, List<int> ids) async =>
      _request(
        'PATCH',
        '/sms/thread',
        query: {'iccid': iccid, 'peer': peer},
        body: {'message_ids': ids},
      );

  Future<SmsSendResult> sendSms(
    SmsSender sender,
    String phone,
    String message, {
    bool reply = false,
    int? replyToId,
  }) async {
    const uncertain = (
      status: SmsSubmission.uncertain,
      destination: '',
      notice: '',
    );
    try {
      final result = object(
        await _request(
          'POST',
          '/sms/send',
          body: {
            'pool_id': sender.poolId,
            'number_id': sender.id,
            'phone': phone,
            'message': message,
            'purpose': reply ? 'reply' : 'marketing',
            if (replyToId != null) 'reply_to_id': replyToId,
          },
          timeout: const Duration(seconds: 90),
        ),
      );
      if (result['status'] == 'queued') {
        return (
          status: SmsSubmission.queued,
          destination: phone,
          notice: textOf(result, 'message'),
        );
      }
      final status =
          result['status'] == 'ok' &&
              (result['delivery_state'] == 'acked' ||
                  result['delivery_state'] == 'pending')
          ? SmsSubmission.submitted
          : SmsSubmission.uncertain;
      return (
        status: status,
        destination: textOf(result, 'destination'),
        notice: '',
      );
    } on ApiTransportError {
      // A missing response does not establish that the modem did not submit it.
      return uncertain;
    } on FormatException {
      return uncertain;
    } on ApiError catch (error) {
      const beforeSubmission = {
        'sms_access_unavailable',
        'sms_dispatch_unavailable',
      };
      if (error.status == 408 ||
          (error.status >= 500 && !beforeSubmission.contains(error.code))) {
        return uncertain;
      }
      rethrow;
    }
  }

  Stream<PhoneEvent> phoneEvents(int afterId) async* {
    final client = _eventClient();
    final session = token;
    try {
      final request =
          http.Request('GET', _uri('/phone/events', {'after_id': '$afterId'}))
            ..followRedirects = false
            ..headers.addAll({
              ..._headers(),
              'Accept': 'text/event-stream',
              'Last-Event-ID': '$afterId',
            });
      final response = await client
          .send(request)
          .timeout(const Duration(seconds: 15));
      if (response.statusCode == 401) {
        _rejectSession(session);
      }
      if (response.statusCode != 200) {
        throw ApiError(response.statusCode, 'phone_events', '电话状态连接失败');
      }
      final data = <String>[];
      final lines = response.stream
          .transform(utf8.decoder)
          .transform(const LineSplitter())
          .timeout(const Duration(seconds: 65));
      await for (final line in lines) {
        if (line.startsWith('data:')) {
          data.add(line.substring(5).trimLeft());
        } else if (line.isEmpty && data.isNotEmpty) {
          final event = object(jsonDecode(data.join('\n')));
          data.clear();
          final id = event['id'];
          if (id is int && event['call'] is JsonObject) {
            yield PhoneEvent(id, PhoneCall.fromJson(object(event['call'])));
          }
        }
      }
    } finally {
      client.close();
    }
  }

  void dispose() => _client.close();
}

typedef VoidCallback = void Function();
