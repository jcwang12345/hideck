import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:crypto/crypto.dart';
// Match the Material API used by the rest of the app.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:http/http.dart' as http;
import 'package:path_provider/path_provider.dart';

import 'api.dart';

class _AndroidRelease {
  _AndroidRelease(JsonObject value)
    : name = textOf(value, 'version_name'),
      code = value['version_code'] as int,
      notes = textOf(value, 'notes'),
      size = value['size'] as int,
      digest = textOf(value, 'sha256') {
    if (name.isEmpty ||
        code < 1 ||
        size < 1 ||
        size > 200 * 1024 * 1024 ||
        !RegExp(r'^[0-9a-f]{64}$').hasMatch(digest)) {
      throw const FormatException('更新信息有误');
    }
  }

  final String name;
  final int code;
  final String notes;
  final int size;
  final String digest;

  Uri get download => Uri.parse(
    '${HideckApi.server}/api/app-releases/android/download/$code-$digest',
  );
}

class AndroidAppUpdates extends StatefulWidget {
  const AndroidAppUpdates({super.key, required this.builder});

  final Widget Function(VoidCallback? checkForUpdates) builder;

  @override
  State<AndroidAppUpdates> createState() => _AndroidAppUpdatesState();
}

class _AndroidAppUpdatesState extends State<AndroidAppUpdates>
    with WidgetsBindingObserver {
  static const _channel = MethodChannel('hideck/app-updates');
  static final _latest = Uri.parse(
    '${HideckApi.server}/api/app-releases/android/latest',
  );
  bool _busy = false;
  _AndroidRelease? _awaitingPermission;

  @override
  void initState() {
    super.initState();
    if (!Platform.isAndroid) return;
    WidgetsBinding.instance.addObserver(this);
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) unawaited(_check(manual: false));
    });
  }

  @override
  void dispose() {
    if (Platform.isAndroid) WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state != AppLifecycleState.resumed) return;
    final release = _awaitingPermission;
    if (release == null) return;
    _awaitingPermission = null;
    unawaited(_continueAfterPermission(release));
  }

  void _message(String text) {
    if (!mounted) return;
    ScaffoldMessenger.of(context)
      ..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(content: Text(text)));
  }

  Future<void> _check({required bool manual}) async {
    if (_busy || _awaitingPermission != null) return;
    _busy = true;
    _AndroidRelease? selected;
    final client = http.Client();
    try {
      final version = await _channel.invokeMethod<int>('versionCode');
      if (version == null) throw StateError('无法读取当前版本');
      final request = http.Request('GET', _latest)..followRedirects = false;
      final response = await client
          .send(request)
          .then(http.Response.fromStream)
          .timeout(const Duration(seconds: 8));
      if (response.statusCode != 200) throw StateError('更新服务暂不可用');
      final value = object(
        jsonDecode(utf8.decode(response.bodyBytes)),
      )['release'];
      final release = value == null ? null : _AndroidRelease(object(value));
      if (!mounted) return;
      if (release == null || release.code <= version) {
        if (manual) _message(release == null ? '服务器暂无已发布版本' : '已是最新版本');
        return;
      }
      if (ModalRoute.of(context)?.isCurrent != true ||
          WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
        return;
      }
      final update = await showDialog<bool>(
        context: context,
        builder: (dialogContext) => AlertDialog(
          title: Text('发现新版本 ${release.name}'),
          content: SingleChildScrollView(
            child: Text(
              release.notes.isEmpty
                  ? '安装包 ${(release.size / (1024 * 1024)).toStringAsFixed(1)} MB'
                  : release.notes,
            ),
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(dialogContext, false),
              child: const Text('稍后'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(dialogContext, true),
              child: const Text('立即更新'),
            ),
          ],
        ),
      );
      if (update == true) selected = release;
    } catch (_) {
      if (manual) _message('检查更新失败，请稍后再试');
    } finally {
      client.close();
      _busy = false;
    }
    if (selected != null && mounted) {
      await _install(selected, askPermission: true);
    }
  }

  Future<void> _continueAfterPermission(_AndroidRelease release) async {
    // A fast settings round trip can resume before the channel reply arrives.
    while (mounted && _busy) {
      await Future<void>.delayed(const Duration(milliseconds: 50));
    }
    if (mounted) await _install(release, askPermission: false);
  }

  Future<void> _install(
    _AndroidRelease release, {
    required bool askPermission,
  }) async {
    if (_busy) return;
    _busy = true;
    final client = http.Client();
    File? package;
    var installerOpened = false;
    try {
      if (await _channel.invokeMethod<bool>('canInstall') != true) {
        if (askPermission) {
          _awaitingPermission = release;
          _message('请允许 sky-card 安装应用，返回后将继续下载');
          await _channel.invokeMethod<void>('openInstallSettings');
        } else {
          _message('安装权限未开启，可在「我的」中重新检查更新');
        }
        return;
      }
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(
          duration: Duration(minutes: 15),
          content: Row(
            children: [
              SizedBox(
                width: 18,
                height: 18,
                child: CircularProgressIndicator(strokeWidth: 2),
              ),
              SizedBox(width: 12),
              Text('正在下载并校验更新…'),
            ],
          ),
        ),
      );

      final temp = await getTemporaryDirectory();
      final directory = await Directory(
        '${temp.path}/app-updates',
      ).create(recursive: true);
      package = File('${directory.path}/update.apk');
      final request = http.Request('GET', release.download)
        ..followRedirects = false;
      final response = await client
          .send(request)
          .timeout(const Duration(seconds: 15));
      if (response.statusCode != 200 ||
          (response.contentLength != null &&
              response.contentLength != release.size)) {
        throw const FormatException('安装包下载失败');
      }
      final output = await package.open(mode: FileMode.write);
      var received = 0;
      Digest actual;
      try {
        final chunks = response.stream
            .timeout(const Duration(seconds: 30))
            .asyncMap((chunk) async {
              received += chunk.length;
              if (received > release.size) {
                throw const FormatException('安装包大小不符');
              }
              await output.writeFrom(chunk);
              return chunk;
            });
        actual = await sha256
            .bind(chunks)
            .first
            .timeout(const Duration(minutes: 12));
      } finally {
        client.close();
        await output.close();
      }
      if (received != release.size || actual.toString() != release.digest) {
        throw const FormatException('安装包校验失败，请重试');
      }
      if (!mounted) return;
      if (WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
        _message('请回到 sky-card 后重新检查更新');
        return;
      }
      await _channel.invokeMethod<void>('install', release.code);
      installerOpened = true;
      if (mounted) ScaffoldMessenger.of(context).hideCurrentSnackBar();
    } on PlatformException catch (error) {
      _awaitingPermission = null;
      _message(error.message ?? '无法打开安装程序');
    } on FormatException catch (error) {
      _message(error.message);
    } catch (_) {
      _message('更新失败，请检查网络与存储空间后重试');
    } finally {
      client.close();
      if (package != null && !installerOpened) {
        try {
          await package.delete();
        } on FileSystemException {
          // An interrupted download may not have created a file.
        }
      }
      _busy = false;
    }
  }

  @override
  Widget build(BuildContext context) => widget.builder(
    Platform.isAndroid ? () => unawaited(_check(manual: true)) : null,
  );
}
