import 'dart:async';

import 'package:flutter/foundation.dart';

import 'api.dart';
import 'call_media.dart';
import 'call_presentation.dart';
import 'phone_audio.dart';

enum DialPhase { idle, preparing, submitting, uncertain, active, ending }

String? validatedCallee(String input) {
  final number = input.trim().replaceAll(RegExp(r'[ ()\-]'), '');
  return RegExp(r'^(?:\+[1-9][0-9]{6,14}|[0-9]{7,15})$').hasMatch(number)
      ? number
      : null;
}

String visibleError(Object error, String fallback) {
  if (error is ApiError) return error.message;
  if (error is ApiTransportError) return error.message;
  if (error is StateError) return error.message;
  return fallback;
}

class DialController extends ChangeNotifier {
  DialController(this.api, this.media);

  final HideckApi api;
  final CallMedia media;
  DialPhase phase = DialPhase.idle;
  bool? authorized;
  bool managed = false;
  bool countryRouting = false;
  List<DialCountry> dialCountries = const [];
  String destinationRegion = '';
  List<BoundDialLine> boundLines = const [];
  String selectedNumberID = '';
  String? _nextNumberID;
  bool otherCall = false;
  bool muted = false;
  CallAudioState audio = (available: const [], current: null);
  bool switchingAudio = false;
  String message = '';
  PhoneCall? call;
  PhoneCall? incoming;
  String? _dismissedSharedCall;
  bool incomingAction = false;
  MediaPackets packetCounts = const MediaPackets();

  Timer? _poller;
  Timer? _reconnect;
  StreamSubscription<PhoneEvent>? _subscription;
  MediaTicket? _ticket;
  DateTime? _submissionAt;
  DateTime? _unknownUntil;
  String? _attemptPeer;
  String? _attemptTaskID;
  Completer<({bool answered, PhoneCall? terminal})>? _taskAttempt;
  bool _taskAnswered = false;
  String? _answeringId;
  int _cursor = 0;
  int _missingSnapshots = 0;
  bool _syncing = false;
  bool _disposed = false;
  int _availabilityRevision = 0;

  bool get busy => phase != DialPhase.idle;
  bool get canDial =>
      !busy &&
      !otherCall &&
      authorized == true &&
      (!managed || boundLines.isNotEmpty);
  BoundDialLine? get displayedNumber {
    if (boundLines.length < 2) return boundLines.firstOrNull;
    final id = selectedNumberID.isNotEmpty
        ? selectedNumberID
        : _nextNumberID ?? boundLines.first.id;
    return boundLines.where((line) => line.id == id).firstOrNull;
  }

  bool get automaticSelection =>
      (countryRouting || _nextNumberID != null) && selectedNumberID.isEmpty;
  bool get answering => _answeringId != null;
  String get currentPeer =>
      call?.peer.isNotEmpty == true ? call!.peer : _attemptPeer ?? '';

  void start() {
    unawaited(refreshAvailability());
    unawaited(sync());
    _listen();
    _poller = Timer.periodic(const Duration(seconds: 2), (_) {
      unawaited(sync());
    });
  }

  Future<void> answer(PhoneCall pending) async {
    if (busy || incomingAction || incoming?.id != pending.id) return;
    incomingAction = true;
    phase = DialPhase.preparing;
    call = null;
    message = '';
    packetCounts = const MediaPackets();
    _answeringId = pending.id;
    _attemptPeer = pending.peer;
    _notify();
    try {
      final ticket = await media.prepare(microphone: true);
      if (_disposed) {
        await media.close();
        return;
      }
      _ticket = ticket;
      phase = DialPhase.submitting;
      _notify();
      final answered = await api.answer(pending, ticket);
      if (_disposed || _ticket != ticket) return;
      if (incoming?.id == pending.id) incoming = null;
      await _applyCall(answered);
    } catch (error) {
      if (_disposed || (phase == DialPhase.active && call != null)) return;
      if (phase == DialPhase.submitting &&
          (error is ApiTransportError ||
              error is FormatException ||
              (error is ApiError && error.status >= 500))) {
        phase = DialPhase.uncertain;
        _unknownUntil = DateTime.now().add(const Duration(seconds: 25));
        message = pending.canJoin ? '正在确认加入结果' : '正在确认接听结果';
      } else if (phase == DialPhase.preparing ||
          phase == DialPhase.submitting) {
        await _finish(visibleError(error, pending.canJoin ? '加入通话失败' : '接听失败'));
      }
      await sync();
    } finally {
      incomingAction = false;
      _notify();
    }
  }

  Future<void> reject(PhoneCall pending) async {
    if (incomingAction || incoming?.id != pending.id) return;
    if (pending.canJoin) {
      _dismissedSharedCall = pending.id;
      incoming = null;
      _notify();
      return;
    }
    incomingAction = true;
    _notify();
    try {
      await api.reject(pending);
      if (incoming?.id == pending.id) incoming = null;
    } catch (error) {
      throw StateError(visibleError(error, '拒接失败'));
    } finally {
      incomingAction = false;
      _notify();
      await sync();
    }
  }

  Future<void> refreshAvailability() async {
    final revision = ++_availabilityRevision;
    try {
      final access = await api.dispatchAccess();
      if (_disposed || revision != _availabilityRevision) return;
      authorized = access.authorized;
      managed = access.managed;
      countryRouting = access.countryRouting;
      dialCountries = access.dialCountries;
      if (!dialCountries.any(
        (country) => country.region == destinationRegion,
      )) {
        destinationRegion = '';
      }
      boundLines = access.lines;
      _nextNumberID = access.nextNumberID;
      if (!boundLines.any((line) => line.id == selectedNumberID)) {
        selectedNumberID = '';
      }
    } catch (error) {
      if (_disposed || revision != _availabilityRevision) return;
      authorized = null;
      message = visibleError(error, '查询线路授权失败');
    }
    _notify();
  }

  void selectNumber(String id) {
    if (busy || (id.isNotEmpty && !boundLines.any((line) => line.id == id))) {
      return;
    }
    selectedNumberID = id;
    _notify();
  }

  void selectDestinationRegion(String region) {
    if (busy) return;
    destinationRegion = region;
    _notify();
  }

  Future<void> dial(
    String value, {
    String taskItemID = '',
    String? taskRegion,
    bool taskSequence = false,
  }) async {
    if (!canDial) return;
    final number = validatedCallee(value);
    if (number == null) {
      message = '请输入有效的被叫号码，国际号码请加 + 和国家区号';
      _notify();
      return;
    }
    final source = automaticSelection ? '' : displayedNumber?.id ?? '';
    selectedNumberID = '';
    phase = DialPhase.preparing;
    _attemptPeer = number;
    _attemptTaskID = taskSequence ? taskItemID : null;
    message = '';
    call = null;
    packetCounts = const MediaPackets();
    _notify();
    try {
      final ticket = await media.prepare(microphone: true);
      if (_disposed) {
        await media.close();
        return;
      }
      _ticket = ticket;
      _submissionAt = DateTime.now();
      phase = DialPhase.submitting;
      _notify();
      final result = await api.dial(
        number,
        ticket,
        numberId: source,
        destinationRegion: taskRegion ?? destinationRegion,
        taskItemID: taskItemID,
        taskSequence: taskSequence,
      );
      if (_disposed || _ticket != ticket) return;
      if (phase == DialPhase.submitting || call == null) {
        await _applyCall(result);
      }
    } catch (error) {
      if (_disposed) return;
      if ((phase == DialPhase.submitting) &&
          (error is ApiTransportError ||
              error is FormatException ||
              (error is ApiError && error.status >= 500))) {
        _unknownUntil = _submissionAt!.add(const Duration(seconds: 75));
        phase = DialPhase.uncertain;
        message = '正在确认本次请求是否已经拨出';
        _notify();
        await sync();
      } else if (phase == DialPhase.preparing ||
          phase == DialPhase.submitting) {
        await _finish(visibleError(error, '呼叫准备失败'));
      }
    }
  }

  Future<({bool answered, PhoneCall? terminal})> dialTaskAndWait(
    String id,
    String number,
    String region,
  ) async {
    if (!canDial || validatedCallee(number) == null || _disposed) {
      return (answered: false, terminal: null);
    }
    final completion = Completer<({bool answered, PhoneCall? terminal})>();
    _taskAttempt = completion;
    _taskAnswered = false;
    await dial(number, taskItemID: id, taskRegion: region, taskSequence: true);
    return completion.future;
  }

  Future<void> hangup() async {
    final active = call;
    final ticket = _ticket;
    if (active == null || ticket == null || phase != DialPhase.active) return;
    if (active.sharedGuest) _dismissedSharedCall = active.id;
    phase = DialPhase.ending;
    _notify();
    try {
      await api.hangup(active, ticket);
      if (_ticket == ticket)
        await _finish(active.sharedGuest ? '已离开通话' : '已挂断');
    } catch (error) {
      if (_ticket != ticket) return;
      phase = DialPhase.active;
      message = visibleError(error, '挂断状态待确认');
      _notify();
      await sync();
    }
  }

  Future<void> sendDtmf(String digit) async {
    final active = call;
    final ticket = _ticket;
    if (active == null ||
        active.status != 'connected' ||
        ticket == null ||
        active.sharedGuest) {
      return;
    }
    try {
      await api.dtmf(active, ticket, digit);
    } catch (error) {
      message = visibleError(error, '按键发送失败');
      _notify();
    }
  }

  Future<void> refreshAudioOutputs() async {
    final ticket = _ticket;
    if (ticket == null || phase != DialPhase.active) return;
    try {
      final outputs = await media.audioOutputs();
      if (_ticket != ticket || phase != DialPhase.active) return;
      audio = outputs;
      _notify();
    } catch (_) {
      // Device enumeration can fail during teardown or when USB/Bluetooth disconnects.
    }
  }

  Future<String?> selectAudioOutput(CallAudioOutput output) async {
    final ticket = _ticket;
    if (ticket == null || phase != DialPhase.active || switchingAudio) {
      return null;
    }
    switchingAudio = true;
    _notify();
    try {
      await media.selectOutput(output);
      return null;
    } catch (error) {
      return _ticket == ticket ? visibleError(error, '无法切换当前音频输出') : null;
    } finally {
      if (_ticket == ticket) {
        switchingAudio = false;
        await refreshAudioOutputs();
        _notify();
      }
    }
  }

  void toggleMute() {
    if (phase != DialPhase.active) return;
    muted = !muted;
    media.mute(muted);
    _notify();
  }

  Future<void> sync() async {
    if (_disposed || _syncing || phase == DialPhase.preparing) return;
    _syncing = true;
    final ticket = _ticket;
    try {
      final calls = await api.activeCalls(ticket?.lease);
      if (_disposed || _ticket != ticket || phase == DialPhase.preparing) {
        return;
      }
      PhoneCall? owned;
      for (final current in calls) {
        if (ticket != null &&
            (current.id == call?.id || current.mediaId == ticket.id)) {
          owned = current;
          break;
        }
      }
      final incomingCalls = calls.where(
        (item) =>
            item.isIncoming &&
            !(item.canJoin && item.id == _dismissedSharedCall),
      );
      incoming =
          incomingCalls.where((item) => item.id == incoming?.id).firstOrNull ??
          incomingCalls.firstOrNull;
      otherCall = calls.any((item) => item.isActive && item.id != owned?.id);
      if (owned != null) {
        _missingSnapshots = 0;
        await _applyCall(owned);
        if (!switchingAudio) unawaited(refreshAudioOutputs());
        if (owned.status == 'connected') {
          try {
            final counts = await media.packets();
            if (_ticket == ticket) packetCounts = counts;
          } catch (_) {
            // Native statistics may be unavailable during media shutdown.
          }
        }
      } else if (ticket != null &&
          (phase == DialPhase.active || phase == DialPhase.ending)) {
        if (++_missingSnapshots >= 2) await _completeFromHistory();
      } else if (phase == DialPhase.uncertain) {
        if (DateTime.now().isAfter(_unknownUntil!)) {
          await _completeFromHistory();
        }
      }
      _notify();
    } catch (_) {
      // A failed snapshot does not imply that the call has ended.
    } finally {
      _syncing = false;
    }
  }

  Future<void> _completeFromHistory() async {
    final before = _ticket;
    final phaseBefore = phase;
    for (final record in await api.history()) {
      if (_ticket != before) return;
      final started = record.startedAt;
      final matchesSubmission =
          phaseBefore == DialPhase.uncertain &&
          _answeringId == null &&
          record.direction == 'outbound' &&
          record.peer == _attemptPeer &&
          (_attemptTaskID == null || record.taskItemID == _attemptTaskID) &&
          started != null &&
          _submissionAt != null &&
          !started.isBefore(
            _submissionAt!.subtract(const Duration(seconds: 4)),
          );
      if (record.id == call?.id ||
          record.id == _answeringId ||
          matchesSubmission) {
        await _applyCall(record);
        return;
      }
    }
    if (_ticket == before) {
      await _finish(
        phaseBefore == DialPhase.uncertain
            ? _answeringId == null
                  ? '未确认拨号结果，请先检查通话记录'
                  : '未确认接听结果'
            : '通话已结束',
      );
    }
  }

  void _listen() {
    if (_disposed) return;
    _subscription = api
        .phoneEvents(_cursor)
        .listen(
          (event) {
            if (event.id <= _cursor) return;
            _cursor = event.id;
            final ticket = _ticket;
            if (ticket != null &&
                !event.call.canJoin &&
                (event.call.id == call?.id ||
                    event.call.mediaId == ticket.id)) {
              unawaited(_applyCall(event.call));
            } else {
              unawaited(sync());
            }
          },
          onError: (Object _) => _retryEvents(),
          onDone: _retryEvents,
          cancelOnError: true,
        );
  }

  void _retryEvents() {
    if (_disposed || _reconnect?.isActive == true) return;
    _reconnect = Timer(const Duration(seconds: 3), () {
      // An active snapshot covers gaps in the in-memory server event buffer.
      unawaited(sync());
      _listen();
    });
  }

  Future<void> _applyCall(PhoneCall update) async {
    if (_ticket == null) return;
    call = update;
    if (_taskAttempt != null &&
        (update.answeredAt != null ||
            update.status == 'connected' ||
            update.status == 'completed')) {
      _taskAnswered = true;
    }
    if (update.isActive) {
      final enteringActive =
          phase != DialPhase.active && phase != DialPhase.ending;
      if (phase != DialPhase.ending) phase = DialPhase.active;
      if (enteringActive) unawaited(refreshAudioOutputs());
      message = '';
      _notify();
    } else {
      await _finish(callResultLabel(update));
    }
  }

  Future<void> _finish(String description) async {
    final outgoing = _answeringId == null && _submissionAt != null;
    _ticket = null;
    _answeringId = null;
    _submissionAt = null;
    _attemptTaskID = null;
    _missingSnapshots = 0;
    phase = DialPhase.ending;
    message = description;
    _notify();
    await media.close();
    _attemptPeer = null;
    phase = DialPhase.idle;
    muted = false;
    audio = (available: const [], current: null);
    switchingAudio = false;
    _notify();
    final completion = _taskAttempt;
    _taskAttempt = null;
    completion?.complete((
      answered: _taskAnswered,
      terminal: call?.isActive == false ? call : null,
    ));
    if (outgoing && !_disposed) unawaited(refreshAvailability());
  }

  void _notify() {
    if (!_disposed) notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _taskAttempt?.complete((answered: _taskAnswered, terminal: null));
    _taskAttempt = null;
    _poller?.cancel();
    _reconnect?.cancel();
    unawaited(_subscription?.cancel());
    unawaited(media.close());
    super.dispose();
  }
}
