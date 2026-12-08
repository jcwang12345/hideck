import 'api.dart';

String callStatus(String status) => switch (status) {
  'calling' => '正在呼叫',
  'ringing' => '正在响铃',
  'connected' => '已接通',
  'waiting' || 'held' => '保持中',
  'failed' => '呼叫失败',
  'missed' => '未接听',
  'rejected' => '已拒接',
  'declined' => '对方已拒接',
  'busy' => '对方忙线',
  'completed' => '已结束',
  _ => '通话状态未知',
};

bool hasBusyCallResult(PhoneCall call) {
  if (call.answeredAt != null ||
      call.endReason.trim().toLowerCase() == 'local_hangup' ||
      call.outcomeKind == 'local_canceled') {
    return false;
  }
  return call.status == 'busy' ||
      (call.status == 'failed' &&
          (call.outcomeKind == 'busy' ||
              call.sipCode == 486 ||
              call.sipCode == 600));
}

String callResultLabel(PhoneCall call) {
  if (call.isActive) return callStatus(call.status);

  final reason = call.endReason.trim().toLowerCase();
  if (call.answeredAt == null && call.outcomeKind == 'no_answer') return '无人接听';
  if (reason == 'local_hangup') return '已挂断';
  if (call.answeredAt != null && call.status == 'failed') return '通话中断';
  if (call.status == 'missed') return '未接听';
  if (reason == 'remote_bye') return '对方已挂断';
  if (hasBusyCallResult(call)) {
    return call.direction == 'inbound' ? '未接（忙线）' : '对方忙线';
  }
  if (call.answeredAt == null &&
      (reason == 'local_cancel' ||
          reason == 'local_canceled' ||
          call.outcomeKind == 'local_canceled')) {
    return '已取消';
  }
  return callStatus(call.status);
}
