import 'dart:io';

import 'package:crypto/crypto.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hideck_mobile/update_download.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

void main() {
  final uri = Uri.https('updates.example', '/download/app.apk');
  final apk = List<int>.generate(16, (index) => index);
  final digest = sha256.convert(apk).toString();
  late Directory directory;
  late File partial;
  late File package;

  setUp(() async {
    directory = await Directory.systemTemp.createTemp('sky-card-update-test');
    partial = File('${directory.path}/$digest.part');
    package = File('${directory.path}/update.apk');
  });

  tearDown(() => directory.delete(recursive: true));

  http.StreamedResponse ranged(
    http.BaseRequest request, {
    Stream<List<int>>? body,
    int startOffset = 0,
  }) {
    final range = request.headers['Range']!.substring(6).split('-');
    final first = int.parse(range.first);
    final last = int.parse(range.last);
    return http.StreamedResponse(
      body ?? Stream.value(apk.sublist(first, last + 1)),
      206,
      headers: {
        'content-range': 'bytes ${first + startOffset}-$last/${apk.length}',
      },
      contentLength: last + 1 - first,
    );
  }

  Future<void> download(
    MockClientStreamHandler send, {
    void Function(int)? onProgress,
  }) => downloadAndroidUpdate(
    url: uri,
    directory: directory,
    size: apk.length,
    digest: digest,
    openClient: () => MockClient.streaming(send),
    chunkSize: 8,
    retryDelay: Duration.zero,
    onProgress: onProgress,
  );

  test('resolves release CDN URLs and preserves the old origin fallback', () {
    expect(resolveAndroidUpdateURL(uri, ''), uri);
    expect(
      resolveAndroidUpdateURL(uri, '/apk/stable.apk'),
      Uri.https('updates.example', '/apk/stable.apk'),
    );
    expect(
      resolveAndroidUpdateURL(uri, 'https://cdn.example/apk/build.apk'),
      Uri.https('cdn.example', '/apk/build.apk'),
    );
    for (final invalid in [
      'http://cdn.example/build.apk',
      '//cdn.example/build.apk',
      'https://user:password@cdn.example/build.apk',
    ]) {
      expect(
        () => resolveAndroidUpdateURL(uri, invalid),
        throwsFormatException,
      );
    }
  });

  test(
    'follows CDN redirects with the original byte range and no credentials',
    () async {
      final hosts = <String>[];
      await partial.writeAsBytes(apk.sublist(0, 5));
      await download((request, _) async {
        hosts.add(request.url.host);
        expect(request.headers['Range'], isNotEmpty);
        expect(request.headers['Authorization'], isNull);
        expect(request.headers['Accept-Encoding'], 'identity');
        if (request.url.host == 'updates.example') {
          return http.StreamedResponse(
            const Stream.empty(),
            302,
            headers: {
              'location': 'https://cdn.example/signed.apk?asset=example',
            },
          );
        }
        expect(request.headers['Range'], anyOf('bytes=5-12', 'bytes=13-15'));
        return ranged(request);
      });
      expect(hosts, [
        'updates.example',
        'cdn.example',
        'updates.example',
        'cdn.example',
      ]);
      expect(await package.readAsBytes(), apk);
    },
  );

  test('refuses redirects to unencrypted APK downloads', () async {
    await expectLater(
      download((request, _) async {
        expect(request.url, uri);
        return http.StreamedResponse(
          const Stream.empty(),
          307,
          headers: {'location': 'http://cdn.example/build.apk'},
        );
      }),
      throwsFormatException,
    );
    expect(await package.exists(), isFalse);
  });

  test('retries from bytes written before a connection drops', () async {
    final ranges = <String>[];
    final progress = <int>[];
    await download((request, _) async {
      expect(request.headers['Accept-Encoding'], 'identity');
      ranges.add(request.headers['Range']!);
      expect(await package.exists(), isFalse);
      if (ranges.length == 1) {
        return ranged(request, body: Stream.value(apk.sublist(0, 3)));
      }
      return ranged(request);
    }, onProgress: progress.add);
    expect(ranges, ['bytes=0-7', 'bytes=3-10', 'bytes=11-15']);
    expect(progress, [0, 3, 11, 16]);
    expect(await package.readAsBytes(), apk);
    expect(await partial.exists(), isFalse);
  });

  test('a later update attempt resumes the file saved after retries', () async {
    final ranges = <String>[];
    await expectLater(
      download((request, _) async {
        ranges.add(request.headers['Range']!);
        if (ranges.length == 1) {
          return ranged(request, body: Stream.value(apk.sublist(0, 5)));
        }
        throw const SocketException('offline');
      }),
      throwsA(
        isA<UpdateDownloadInterrupted>().having(
          (error) => error.savedBytes,
          'savedBytes',
          5,
        ),
      ),
    );
    expect(ranges.length, 4);
    expect(await partial.readAsBytes(), apk.take(5));
    expect(await package.exists(), isFalse);
    final progress = <int>[];
    await download((request, _) async {
      ranges.add(request.headers['Range']!);
      return ranged(request);
    }, onProgress: progress.add);
    expect(ranges.skip(4), ['bytes=5-12', 'bytes=13-15']);
    expect(progress.first, 5);
    expect(await package.readAsBytes(), apk);
  });

  test(
    'leaves saved bytes intact when a partial response has a bad range',
    () async {
      await partial.writeAsBytes(apk.sublist(0, 5));
      await expectLater(
        download((request, _) async => ranged(request, startOffset: -1)),
        throwsFormatException,
      );
      expect(await partial.readAsBytes(), apk.take(5));
      expect(await package.exists(), isFalse);
    },
  );

  test('rejects a corrupted file before it reaches the installer', () async {
    await partial.writeAsBytes([99, ...apk.sublist(1, 5)]);
    await expectLater(
      download((request, _) async => ranged(request)),
      throwsFormatException,
    );
    expect(await partial.exists(), isFalse);
    expect(await package.exists(), isFalse);
  });

  test('reuses a fully downloaded and verified package', () async {
    await package.writeAsBytes(apk);
    final progress = <int>[];
    await download(
      (_, _) async => throw StateError('Unexpected request'),
      onProgress: progress.add,
    );
    expect(progress, [apk.length]);
    expect(await package.readAsBytes(), apk);
  });
}
