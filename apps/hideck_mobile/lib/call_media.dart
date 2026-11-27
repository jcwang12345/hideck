import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter_webrtc/flutter_webrtc.dart';

import 'api.dart';

class MediaPackets {
  const MediaPackets({this.sent = 0, this.received = 0});

  final int sent;
  final int received;
}

abstract interface class CallMedia {
  Future<MediaTicket> prepare({required bool microphone});
  Future<MediaPackets> packets();
  Future<void> speaker(bool enabled);
  void mute(bool enabled);
  Future<void> close();
}

class NativeCallMedia implements CallMedia {
  NativeCallMedia(this.api);

  final HideckApi api;
  RTCPeerConnection? _peer;
  MediaStream? _microphone;
  MediaTicket? _ticket;

  @override
  Future<MediaTicket> prepare({required bool microphone}) async {
    if (_peer != null) throw StateError('媒体会话已存在');
    try {
      if (defaultTargetPlatform == TargetPlatform.android) {
        await Helper.setAndroidAudioConfiguration(
          AndroidAudioConfiguration.communication,
        );
      }
      final peer = await createPeerConnection({'sdpSemantics': 'unified-plan'});
      _peer = peer;
      final gathered = Completer<void>();
      final connected = Completer<bool>();
      peer.onIceGatheringState = (state) {
        if (state == RTCIceGatheringState.RTCIceGatheringStateComplete &&
            !gathered.isCompleted) {
          gathered.complete();
        }
      };
      peer.onConnectionState = (state) {
        if (connected.isCompleted) return;
        if (state == RTCPeerConnectionState.RTCPeerConnectionStateConnected) {
          connected.complete(true);
        } else if (state ==
                RTCPeerConnectionState.RTCPeerConnectionStateFailed ||
            state == RTCPeerConnectionState.RTCPeerConnectionStateClosed) {
          connected.complete(false);
        }
      };
      peer.onTrack = (event) {
        if (event.track.kind == 'audio') event.track.enabled = true;
      };

      final RTCRtpTransceiver audio;
      if (microphone) {
        final stream = await _openMicrophone();
        _microphone = stream;
        final tracks = stream.getAudioTracks();
        if (tracks.isEmpty) throw StateError('手机未提供麦克风音轨');
        audio = await peer.addTransceiver(
          track: tracks.first,
          init: RTCRtpTransceiverInit(
            direction: TransceiverDirection.SendRecv,
            streams: [stream],
          ),
        );
      } else {
        audio = await peer.addTransceiver(
          kind: RTCRtpMediaType.RTCRtpMediaTypeAudio,
          init: RTCRtpTransceiverInit(direction: TransceiverDirection.RecvOnly),
        );
      }
      final capabilities = microphone
          ? await getRtpSenderCapabilities('audio')
          : await getRtpReceiverCapabilities('audio');
      final pcmu = (capabilities.codecs ?? [])
          .where(
            (codec) =>
                codec.mimeType.toLowerCase() == 'audio/pcmu' &&
                codec.clockRate == 8000,
          )
          .toList();
      if (pcmu.isEmpty) throw StateError('手机 WebRTC 未提供 PCMU 音频');
      await audio.setCodecPreferences(pcmu);

      await peer.setLocalDescription(await peer.createOffer());
      if (peer.iceGatheringState !=
          RTCIceGatheringState.RTCIceGatheringStateComplete) {
        await gathered.future.timeout(
          const Duration(seconds: 12),
          onTimeout: () => throw StateError('手机收集语音候选地址超时'),
        );
      }
      final offer = (await peer.getLocalDescription())?.sdp ?? '';
      if (offer.isEmpty) throw StateError('手机未生成语音协商请求');
      final ticket = await api.createMedia(offer);
      _ticket = ticket;
      await peer.setRemoteDescription(
        RTCSessionDescription(ticket.answer, 'answer'),
      );
      if (!await connected.future.timeout(
        const Duration(seconds: 18),
        onTimeout: () => false,
      )) {
        throw StateError('WebRTC 连接失败，请检查当前网络的 UDP 连通性');
      }
      return ticket;
    } catch (_) {
      await close();
      rethrow;
    }
  }

  Future<MediaStream> _openMicrophone() async {
    try {
      return await navigator.mediaDevices.getUserMedia({
        'audio': {
          'echoCancellation': true,
          'noiseSuppression': true,
          'autoGainControl': true,
          'channelCount': 1,
        },
        'video': false,
      });
    } catch (_) {
      throw StateError('无法启用麦克风，请在手机设置中授权 sky-card');
    }
  }

  @override
  Future<MediaPackets> packets() async {
    final peer = _peer;
    if (peer == null) return const MediaPackets();
    var sent = 0;
    var received = 0;
    for (final report in await peer.getStats()) {
      if (report.type == 'outbound-rtp') {
        sent += _count(report.values['packetsSent']);
      } else if (report.type == 'inbound-rtp') {
        received += _count(report.values['packetsReceived']);
      }
    }
    return MediaPackets(sent: sent, received: received);
  }

  int _count(Object? value) =>
      value is num ? value.toInt() : int.tryParse('$value') ?? 0;

  @override
  Future<void> speaker(bool enabled) => Helper.setSpeakerphoneOn(enabled);

  @override
  void mute(bool enabled) {
    for (final track in _microphone?.getAudioTracks() ?? <MediaStreamTrack>[]) {
      track.enabled = !enabled;
    }
  }

  @override
  Future<void> close() async {
    final peer = _peer;
    final stream = _microphone;
    final ticket = _ticket;
    _peer = null;
    _microphone = null;
    _ticket = null;
    if (peer != null) {
      await _cleanup(peer.close);
      await _cleanup(peer.dispose);
    }
    if (stream != null) {
      for (final track in stream.getTracks()) {
        await _cleanup(track.stop);
      }
      await _cleanup(stream.dispose);
    }
    if (ticket != null) await _cleanup(() => api.releaseMedia(ticket));
  }

  Future<void> _cleanup(Future<void> Function() release) async {
    try {
      await release();
    } catch (_) {
      // Each resource is released independently so a stale session cannot retain the mic.
    }
  }
}
