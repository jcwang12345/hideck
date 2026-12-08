// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'api.dart';
import 'app_updates.dart';
import 'call_screen.dart';
import 'dial_controller.dart';
import 'phone_audio.dart';

class MemberProfile extends StatelessWidget {
  const MemberProfile({
    super.key,
    required this.displayName,
    required this.appVersion,
    required this.onTasks,
    required this.onAccount,
    required this.onSettings,
    this.checkForUpdates,
    this.signOut,
  });

  final String displayName;
  final Future<String> appVersion;
  final VoidCallback onTasks;
  final VoidCallback onAccount;
  final VoidCallback onSettings;
  final VoidCallback? checkForUpdates;
  final VoidCallback? signOut;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    const chevron = Icon(Icons.chevron_right);
    const separator = Divider(height: 1, indent: 16, endIndent: 16);
    return Center(
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 520),
        child: ListView(
          padding: const EdgeInsets.fromLTRB(16, 8, 16, 24),
          children: [
            Material(
              color: Color.alphaBlend(
                colors.primary.withValues(alpha: 0.11),
                phoneScreenSurface(colors),
              ),
              borderRadius: BorderRadius.circular(18),
              clipBehavior: Clip.antiAlias,
              child: ListTile(
                contentPadding: const EdgeInsets.symmetric(horizontal: 20),
                minTileHeight: 68,
                leading: const Icon(Icons.assignment_outlined, size: 28),
                title: Text(
                  '查看呼叫任务',
                  style: theme.textTheme.titleMedium?.copyWith(
                    fontWeight: FontWeight.w700,
                  ),
                ),
                trailing: chevron,
                textColor: colors.primary,
                iconColor: colors.primary,
                onTap: onTasks,
              ),
            ),
            const SizedBox(height: 24),
            Material(
              color: colors.surface,
              borderRadius: BorderRadius.circular(18),
              clipBehavior: Clip.antiAlias,
              child: Column(
                children: [
                  ListTile(
                    leading: const Icon(Icons.person_outline),
                    title: const Text('账户信息'),
                    trailing: _ProfileTrailing(displayName),
                    onTap: onAccount,
                  ),
                  separator,
                  ListTile(
                    leading: const Icon(Icons.settings_outlined),
                    title: const Text('设置'),
                    trailing: chevron,
                    onTap: onSettings,
                  ),
                  if (checkForUpdates != null) ...[
                    separator,
                    ListTile(
                      leading: const Icon(Icons.sync),
                      title: const Text('检查更新'),
                      trailing: FutureBuilder<String>(
                        future: appVersion,
                        builder: (_, snapshot) =>
                            _ProfileTrailing(snapshot.data ?? ''),
                      ),
                      onTap: checkForUpdates,
                    ),
                  ],
                ],
              ),
            ),
            const SizedBox(height: 20),
            Center(
              child: TextButton(onPressed: signOut, child: const Text('退出登录')),
            ),
          ],
        ),
      ),
    );
  }
}

class _ProfileTrailing extends StatelessWidget {
  const _ProfileTrailing(this.value);

  final String value;

  @override
  Widget build(BuildContext context) => Row(
    mainAxisSize: MainAxisSize.min,
    children: [
      if (value.isNotEmpty)
        ConstrainedBox(
          constraints: BoxConstraints(
            maxWidth: (MediaQuery.sizeOf(context).width * 0.27)
                .clamp(0, 125)
                .toDouble(),
          ),
          child: Text(
            value,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              color: Theme.of(context).colorScheme.onSurfaceVariant,
            ),
          ),
        ),
      const Icon(Icons.chevron_right),
    ],
  );
}

String memberDisplayName(JsonObject user) {
  final nickname = textOf(user, 'nickname');
  return nickname.isEmpty ? textOf(user, 'username') : nickname;
}

class MemberAccount extends StatelessWidget {
  const MemberAccount({
    super.key,
    required this.user,
    this.saveNickname,
    this.savePassword,
  });

  final JsonObject user;
  final Future<void> Function(String)? saveNickname;
  final Future<void> Function(String, String)? savePassword;

  Future<void> _edit(BuildContext context, {required bool password}) async {
    final saved = await showDialog<bool>(
      context: context,
      barrierDismissible: false,
      builder: (context) => _AccountDialog(
        nickname: textOf(user, 'nickname'),
        saveNickname: password ? null : saveNickname,
        savePassword: password ? savePassword : null,
      ),
    );
    if (saved != true || !context.mounted) return;
    ScaffoldMessenger.of(
      context,
    ).showSnackBar(SnackBar(content: Text(password ? '密码已更新' : '昵称已保存')));
  }

  @override
  Widget build(BuildContext context) {
    final nickname = textOf(user, 'nickname');
    return ListView(
      children: [
        ListTile(
          leading: const Icon(Icons.person_outline),
          title: const Text('登录账号'),
          subtitle: SelectableText(textOf(user, 'username')),
        ),
        ListTile(
          leading: const Icon(Icons.edit_outlined),
          title: const Text('昵称'),
          subtitle: Text(nickname.isEmpty ? '未设置' : nickname),
          trailing: saveNickname == null
              ? null
              : const Icon(Icons.chevron_right),
          onTap: saveNickname == null
              ? null
              : () => _edit(context, password: false),
        ),
        ListTile(
          leading: const Icon(Icons.badge_outlined),
          title: const Text('角色'),
          subtitle: Text(switch (textOf(user, 'enterprise_role')) {
            'admin' => '企业管理员',
            'employee' => '企业员工',
            _ => '普通用户',
          }),
        ),
        if (savePassword != null)
          ListTile(
            leading: const Icon(Icons.lock_outline),
            title: const Text('修改密码'),
            trailing: const Icon(Icons.chevron_right),
            onTap: () => _edit(context, password: true),
          ),
      ],
    );
  }
}

class _AccountDialog extends StatefulWidget {
  const _AccountDialog({
    required this.nickname,
    required this.saveNickname,
    required this.savePassword,
  });

  final String nickname;
  final Future<void> Function(String)? saveNickname;
  final Future<void> Function(String, String)? savePassword;

  @override
  State<_AccountDialog> createState() => _AccountDialogState();
}

class _AccountDialogState extends State<_AccountDialog> {
  late final _nickname = TextEditingController(text: widget.nickname);
  final _current = TextEditingController();
  final _new = TextEditingController();
  final _confirmation = TextEditingController();
  bool _saving = false;
  String? _error;

  bool get _password => widget.savePassword != null;

  Future<void> _save() async {
    if (_saving) return;
    if (_password) {
      final error = switch ((_current.text, _new.text, _confirmation.text)) {
        ('', _, _) => '请输入当前密码',
        (_, final value, _) when value.runes.length < 8 => '新密码至少 8 位',
        (_, final value, final confirmation) when value != confirmation =>
          '两次输入的新密码不一致',
        (final current, final value, _) when current == value =>
          '请输入与当前密码不同的新密码',
        _ => null,
      };
      if (error != null) {
        setState(() => _error = error);
        return;
      }
    }
    setState(() {
      _error = null;
      _saving = true;
    });
    try {
      if (_password) {
        await widget.savePassword!(_current.text, _new.text);
      } else {
        await widget.saveNickname!(_nickname.text.trim());
      }
      if (!mounted) return;
      final route = ModalRoute.of(context)!;
      if (route.isCurrent) {
        Navigator.of(context).pop(true);
      } else {
        route.navigator?.removeRoute(route, true);
      }
    } catch (error) {
      if (!mounted) return;
      setState(() {
        _error = visibleError(error, '保存失败，请稍后再试');
        _saving = false;
      });
    }
  }

  @override
  void dispose() {
    _nickname.dispose();
    _current.dispose();
    _new.dispose();
    _confirmation.dispose();
    super.dispose();
  }

  Widget _secret(String label, TextEditingController controller) => TextField(
    controller: controller,
    enabled: !_saving,
    obscureText: true,
    enableSuggestions: false,
    autocorrect: false,
    decoration: InputDecoration(labelText: label),
  );

  @override
  Widget build(BuildContext context) => PopScope(
    canPop: !_saving,
    child: AlertDialog(
      title: Text(_password ? '修改密码' : '修改昵称'),
      scrollable: true,
      content: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (_password) ...[
            _secret('当前密码', _current),
            _secret('新密码', _new),
            _secret('确认新密码', _confirmation),
          ] else
            TextField(
              controller: _nickname,
              enabled: !_saving,
              autofocus: true,
              maxLength: 32,
              decoration: const InputDecoration(labelText: '昵称'),
              onSubmitted: (_) => _save(),
            ),
          if (_error case final error?)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: Text(
                error,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ),
        ],
      ),
      actions: [
        TextButton(
          onPressed: _saving ? null : () => Navigator.of(context).pop(),
          child: const Text('取消'),
        ),
        FilledButton(
          onPressed: _saving ? null : _save,
          child: Text(_saving ? '正在保存…' : '保存'),
        ),
      ],
    ),
  );
}

class MemberSettings extends StatelessWidget {
  const MemberSettings({super.key, required this.appVersion});

  final Future<String> appVersion;

  Future<void> _openAppSettings(BuildContext context) async {
    try {
      await openAndroidAppSettings();
    } catch (_) {
      if (!context.mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(content: Text('请从手机系统设置打开 sky-card 的应用权限')),
      );
    }
  }

  @override
  Widget build(BuildContext context) => ListView(
    children: [
      if (PhoneAudio.supported) const _RingtoneSetting(),
      ListTile(
        leading: const Icon(Icons.notifications_outlined),
        title: const Text('应用权限与通知'),
        trailing: const Icon(Icons.chevron_right),
        onTap: () => _openAppSettings(context),
      ),
      const ListTile(
        leading: Icon(Icons.dns_outlined),
        title: Text('服务器地址'),
        subtitle: SelectableText(HideckApi.server),
      ),
      FutureBuilder<String>(
        future: appVersion,
        builder: (_, snapshot) {
          final version = snapshot.data ?? '';
          return version.isEmpty
              ? const SizedBox.shrink()
              : ListTile(
                  leading: const Icon(Icons.info_outline),
                  title: const Text('当前版本'),
                  subtitle: Text(version),
                );
        },
      ),
    ],
  );
}

class _RingtoneSetting extends StatefulWidget {
  const _RingtoneSetting();

  @override
  State<_RingtoneSetting> createState() => _RingtoneSettingState();
}

class _RingtoneSettingState extends State<_RingtoneSetting> {
  String _title = '系统默认铃声';
  bool _choosing = false;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    try {
      final title = await PhoneAudio.ringtoneTitle();
      if (mounted && !_choosing) setState(() => _title = title);
    } catch (_) {
      // The system default still applies if the saved title cannot be read.
    }
  }

  Future<void> _choose() async {
    setState(() => _choosing = true);
    try {
      final title = await PhoneAudio.chooseRingtone();
      if (mounted && title != null) setState(() => _title = title);
    } catch (_) {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('无法打开系统铃声选择器')));
    } finally {
      if (mounted) setState(() => _choosing = false);
    }
  }

  @override
  Widget build(BuildContext context) => ListTile(
    leading: const Icon(Icons.ring_volume_outlined),
    title: const Text('来电铃声'),
    subtitle: Text(_title),
    trailing: const Icon(Icons.chevron_right),
    onTap: _choosing ? null : _choose,
  );
}
