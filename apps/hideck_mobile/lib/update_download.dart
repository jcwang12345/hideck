import 'dart:async';
import 'dart:io';

import 'package:crypto/crypto.dart';
import 'package:http/http.dart' as http;

const androidUpdateDownloadTimeout = Duration(minutes: 20);

class UpdateDownloadInterrupted implements Exception {
  const UpdateDownloadInterrupted(this.savedBytes);

  final int savedBytes;
}

final _contentRange = RegExp(r'^bytes ([0-9]+)-([0-9]+)/([0-9]+)$');
final _partialName = RegExp(r'^[0-9a-f]{64}\.part$');

Uri resolveAndroidUpdateURL(Uri fallback, String advertised) {
  if (advertised.isEmpty) return fallback;
  final parsed = Uri.tryParse(advertised);
  if (parsed == null ||
      (!parsed.hasScheme &&
          (parsed.hasAuthority || !parsed.path.startsWith('/')))) {
    throw const FormatException('安装包下载地址无效');
  }
  final resolved = fallback.resolveUri(parsed);
  if (!_isSecureDownloadURL(resolved)) {
    throw const FormatException('安装包下载地址必须使用 HTTPS');
  }
  return resolved;
}

bool _isSecureDownloadURL(Uri uri) =>
    uri.scheme == 'https' &&
    uri.host.isNotEmpty &&
    uri.userInfo.isEmpty &&
    !uri.hasFragment;

/// Download the published APK into the Android installer's cache path.
/// An interrupted download leaves a partial file keyed to that exact APK.
Future<void> downloadAndroidUpdate({
  required Uri url,
  required Directory directory,
  required int size,
  required String digest,
  void Function(int)? onProgress,
  http.Client Function() openClient = http.Client.new,
  int chunkSize = 8 * 1024 * 1024,
  Duration retryDelay = const Duration(seconds: 1),
}) async {
  final package = File('${directory.path}/update.apk');
  if (await package.exists() && await package.length() == size) {
    if ((await sha256.bind(package.openRead()).first).toString() == digest) {
      onProgress?.call(size);
      return;
    }
  }
  final partial = File('${directory.path}/$digest.part');
  await for (final entry in directory.list(followLinks: false)) {
    if (entry is File &&
        entry.path != partial.path &&
        _partialName.hasMatch(entry.uri.pathSegments.last)) {
      await entry.delete();
    }
  }
  var received = await partial.exists() ? await partial.length() : 0;
  if (received > size) {
    await partial.delete();
    received = 0;
  }
  onProgress?.call(received);
  final elapsed = Stopwatch()..start();
  var interruptions = 0;
  while (received < size) {
    if (elapsed.elapsed >= androidUpdateDownloadTimeout) {
      throw UpdateDownloadInterrupted(received);
    }
    final last = received + chunkSize >= size
        ? size - 1
        : received + chunkSize - 1;
    try {
      received = await _downloadRange(
        openClient,
        url,
        partial,
        received,
        last,
        size,
        onProgress,
        elapsed: elapsed,
        maxDuration: androidUpdateDownloadTimeout,
      );
      interruptions = 0;
    } on Exception catch (error) {
      if (error is! HttpException &&
          error is! SocketException &&
          error is! TimeoutException &&
          error is! http.ClientException) {
        rethrow;
      }
      received = await partial.exists() ? await partial.length() : 0;
      if (received == size) break;
      if (++interruptions > 3 || elapsed.elapsed >= androidUpdateDownloadTimeout) {
        throw UpdateDownloadInterrupted(received);
      }
      await Future<void>.delayed(retryDelay * interruptions);
    }
  }
  if ((await sha256.bind(partial.openRead()).first).toString() != digest) {
    await partial.delete();
    throw const FormatException('安装包完整性校验失败，请重新下载');
  }
  await partial.rename(package.path);
}

Future<int> _downloadRange(
  http.Client Function() openClient,
  Uri url,
  File partial,
  int first,
  int last,
  int total,
  void Function(int)? onProgress, {
  required Stopwatch elapsed,
  required Duration maxDuration,
}) async {
  final client = openClient();
  try {
    final response = await _requestUpdateRange(client, url, first, last);
    final encoding = response.headers['content-encoding'];
    int end;
    switch (response.statusCode) {
      case 206:
        final match = _contentRange.firstMatch(
          response.headers['content-range'] ?? '',
        );
        final rangeStart = int.tryParse(match?[1] ?? '');
        final rangeEnd = int.tryParse(match?[2] ?? '');
        final rangeSize = int.tryParse(match?[3] ?? '');
        if (rangeStart != first ||
            rangeEnd == null ||
            rangeEnd < first ||
            rangeEnd > last ||
            rangeSize != total) {
          throw const FormatException('下载服务返回了无效的文件范围');
        }
        end = rangeEnd + 1;
      case 200 when first == 0:
        end = total;
      case 408 || 429 || >= 500:
        throw HttpException('更新服务暂不可用', uri: url);
      default:
        throw FormatException(
          response.statusCode == 200 || response.statusCode == 416
              ? '下载服务暂时无法续传，请稍后再试'
              : '安装包下载失败（HTTP ${response.statusCode}）',
        );
    }
    if ((encoding != null && encoding.toLowerCase() != 'identity') ||
        (response.contentLength != null &&
            response.contentLength != end - first)) {
      throw const FormatException('安装包分段长度或编码有误');
    }
    final output = await partial.open(mode: FileMode.append);
    var position = first;
    try {
      await for (final chunk in response.stream.timeout(
        const Duration(seconds: 30),
      )) {
        if (position + chunk.length > end) {
          await output.truncate(first);
          throw const FormatException('安装包分段超出声明的范围');
        }
        await output.writeFrom(chunk);
        position += chunk.length;
        onProgress?.call(position);
        if (elapsed.elapsed >= maxDuration && position < end) {
          throw TimeoutException('本次下载时间已到');
        }
      }
    } finally {
      await output.close();
    }
    if (position != end) {
      throw HttpException('下载连接提前断开', uri: url);
    }
    return position;
  } finally {
    client.close();
  }
}

Future<http.StreamedResponse> _requestUpdateRange(
  http.Client client,
  Uri url,
  int first,
  int last,
) async {
  const timeout = Duration(seconds: 15);
  const redirects = {301, 302, 303, 307, 308};
  final elapsed = Stopwatch()..start();
  var destination = url;
  for (var hop = 0; hop <= 4; hop++) {
    if (!_isSecureDownloadURL(destination)) {
      throw const FormatException('安装包下载跳转必须使用 HTTPS');
    }
    final request = http.Request('GET', destination)
      ..followRedirects = false
      ..headers['Range'] = 'bytes=$first-$last'
      ..headers['Accept-Encoding'] = 'identity';
    final response = await client
        .send(request)
        .timeout(timeout - elapsed.elapsed);
    if (!redirects.contains(response.statusCode)) return response;

    await response.stream.listen(null).cancel();
    final location = response.headers['location'];
    if (location == null || location.isEmpty) {
      throw const FormatException('安装包下载跳转缺少地址');
    }
    destination = destination.resolve(location);
  }
  throw const FormatException('安装包下载跳转次数过多');
}
