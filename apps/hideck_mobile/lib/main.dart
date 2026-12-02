import 'dart:async';

// Keep the Flutter SDK Material API until the Android and iOS toolchains are aligned.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';

import 'api.dart';
import 'app_updates.dart';
import 'call_history_filters.dart';
import 'call_tasks.dart';
import 'call_media.dart';
import 'call_presentation.dart';
import 'call_screen.dart';
import 'contact_editor.dart';
import 'dial_controller.dart';
import 'recording_player.dart';
import 'sms_screen.dart';

void main() => runApp(HideckApp());

class HideckApp extends StatefulWidget {
  HideckApp({super.key, HideckApi? api, FlutterSecureStorage? storage})
    : api = api ?? HideckApi(),
      storage = storage ?? const FlutterSecureStorage();

  final HideckApi api;
  final FlutterSecureStorage storage;

  @override
  State<HideckApp> createState() => _HideckAppState();
}

class _HideckAppState extends State<HideckApp> {
  static const _sessionKey = 'hideck-dev-session';
  HideckApi get _api => widget.api;
  final _username = TextEditingController();
  final _password = TextEditingController();
  final _newPassword = TextEditingController();
  final _confirmation = TextEditingController();
  JsonObject? _user;
  bool _loading = true;
  bool _passwordChange = false;
  bool _showPassword = false;
  String _error = '';

  @override
  void initState() {
    super.initState();
    _api.onUnauthorized = _expired;
    unawaited(_restore());
  }

  Future<void> _restore() async {
    try {
      _api.token = await widget.storage.read(key: _sessionKey) ?? '';
      if (_api.token.isNotEmpty) {
        final user = await _api.currentUser();
        await _acceptUser(user);
      }
    } catch (error) {
      _api.token = '';
      _error = visibleError(error, '请重新登录');
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  Future<void> _acceptUser(JsonObject user) async {
    if (textOf(user, 'role') != 'member' || user['disabled'] == true) {
      try {
        await _api.logout();
      } finally {
        _api.token = '';
        await widget.storage.delete(key: _sessionKey);
      }
      throw StateError('请使用启用的普通用户账号登录');
    }
    await widget.storage.write(key: _sessionKey, value: _api.token);
    if (!mounted) return;
    setState(() {
      _user = user;
      _passwordChange = false;
      _error = '';
    });
    _password.clear();
    _newPassword.clear();
    _confirmation.clear();
  }

  Future<void> _login() async {
    if (_username.text.trim().isEmpty || _password.text.isEmpty) {
      setState(() => _error = '请输入用户名和密码');
      return;
    }
    await _authenticate(() async {
      final result = await _api.login(_username.text.trim(), _password.text);
      final token = textOf(result, 'token');
      if (token.isEmpty) throw StateError('服务器未返回登录会话');
      _api.token = token;
      final user = object(result['user']);
      final credential = object(result['credential']);
      if (textOf(user, 'role') == 'member' &&
          credential['change_required'] == true &&
          credential['management'] != 'environment') {
        if (mounted) setState(() => _passwordChange = true);
        return;
      }
      await _acceptUser(user);
    });
  }

  Future<void> _changePassword() async {
    if (_newPassword.text.isEmpty || _newPassword.text != _confirmation.text) {
      setState(() => _error = '请确认两次输入的新密码一致');
      return;
    }
    await _authenticate(() async {
      final result = await _api.changePassword(
        _password.text,
        _newPassword.text,
      );
      final token = textOf(result, 'token');
      if (token.isEmpty) throw StateError('请使用新密码重新登录');
      _api.token = token;
      await _acceptUser(await _api.currentUser());
    });
  }

  Future<void> _authenticate(Future<void> Function() action) async {
    if (_loading) return;
    setState(() {
      _loading = true;
      _error = '';
    });
    try {
      await action();
    } catch (error) {
      if (!_passwordChange) _api.token = '';
      if (mounted) setState(() => _error = visibleError(error, '登录服务暂不可用'));
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  void _expired() {
    if (_api.token.isEmpty) return;
    _api.token = '';
    unawaited(_forgetSession('登录已过期，请重新登录'));
  }

  Future<void> _signOut() async {
    try {
      if (_api.token.isNotEmpty) await _api.logout();
    } catch (_) {
      // Local sign-out still works when the device is offline.
    } finally {
      _api.token = '';
      await _forgetSession('');
    }
  }

  Future<void> _forgetSession(String message) async {
    if (mounted) {
      setState(() {
        _user = null;
        _passwordChange = false;
        _error = message;
      });
      _password.clear();
      _newPassword.clear();
      _confirmation.clear();
    }
    try {
      await widget.storage.delete(key: _sessionKey);
    } catch (_) {
      // A revoked session will also be rejected by /auth/me on next launch.
    }
  }

  @override
  void dispose() {
    _api.onUnauthorized = null;
    _api.dispose();
    _username.dispose();
    _password.dispose();
    _newPassword.dispose();
    _confirmation.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final user = _user;
    return MaterialApp(
      title: 'sky-card',
      debugShowCheckedModeBanner: false,
      theme: ThemeData(
        colorSchemeSeed: const Color(0xff12658a),
        useMaterial3: true,
      ),
      darkTheme: ThemeData(
        colorSchemeSeed: const Color(0xff12658a),
        brightness: Brightness.dark,
        useMaterial3: true,
      ),
      home: AndroidAppUpdates(
        builder: (checkForUpdates) => user == null
            ? _loginView()
            : MemberHome(
                api: _api,
                user: user,
                signOut: _signOut,
                checkForUpdates: checkForUpdates,
              ),
      ),
    );
  }

  Widget _loginView() => Scaffold(
    body: SafeArea(
      child: Center(
        child: SingleChildScrollView(
          padding: const EdgeInsets.all(24),
          child: ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 400),
            child: AutofillGroup(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                mainAxisSize: MainAxisSize.min,
                children: [
                  const Icon(Icons.dialpad, size: 42),
                  const SizedBox(height: 16),
                  Text(
                    _passwordChange ? '修改登录密码' : '登录 sky-card',
                    textAlign: TextAlign.center,
                    style: const TextStyle(
                      fontWeight: FontWeight.w700,
                      fontSize: 26,
                    ),
                  ),
                  const SizedBox(height: 28),
                  if (_passwordChange) ...[
                    _secretField('新密码', _newPassword),
                    const SizedBox(height: 12),
                    _secretField('确认新密码', _confirmation),
                  ] else ...[
                    TextField(
                      key: const Key('username'),
                      controller: _username,
                      enabled: !_loading,
                      autofillHints: const [AutofillHints.username],
                      textInputAction: TextInputAction.next,
                      decoration: const InputDecoration(
                        labelText: '用户名',
                        border: OutlineInputBorder(),
                      ),
                    ),
                    const SizedBox(height: 12),
                    TextField(
                      key: const Key('password'),
                      controller: _password,
                      enabled: !_loading,
                      obscureText: !_showPassword,
                      autocorrect: false,
                      enableSuggestions: false,
                      autofillHints: const [AutofillHints.password],
                      onSubmitted: (_) => unawaited(_login()),
                      decoration: InputDecoration(
                        labelText: '密码',
                        border: const OutlineInputBorder(),
                        suffixIcon: IconButton(
                          tooltip: _showPassword ? '隐藏密码' : '显示密码',
                          onPressed: () =>
                              setState(() => _showPassword = !_showPassword),
                          icon: Icon(
                            _showPassword
                                ? Icons.visibility_off
                                : Icons.visibility,
                          ),
                        ),
                      ),
                    ),
                  ],
                  const SizedBox(height: 18),
                  if (_error.isNotEmpty) ...[
                    Text(
                      _error,
                      style: const TextStyle(color: Color(0xffb3261e)),
                    ),
                    const SizedBox(height: 12),
                  ],
                  FilledButton(
                    key: const Key('login'),
                    onPressed: _loading
                        ? null
                        : (_passwordChange ? _changePassword : _login),
                    child: Text(
                      _loading ? '正在连接…' : (_passwordChange ? '更新密码' : '登录'),
                    ),
                  ),
                  if (_passwordChange)
                    TextButton(
                      onPressed: _loading ? null : _signOut,
                      child: const Text('返回登录'),
                    ),
                ],
              ),
            ),
          ),
        ),
      ),
    ),
  );

  Widget _secretField(String label, TextEditingController controller) =>
      TextField(
        controller: controller,
        enabled: !_loading,
        obscureText: true,
        decoration: InputDecoration(
          labelText: label,
          border: const OutlineInputBorder(),
        ),
      );
}

class MemberHome extends StatefulWidget {
  const MemberHome({
    super.key,
    required this.api,
    required this.user,
    required this.signOut,
    this.callMedia,
    this.checkForUpdates,
  });

  final HideckApi api;
  final JsonObject user;
  final Future<void> Function() signOut;
  final CallMedia? callMedia;
  final VoidCallback? checkForUpdates;

  @override
  State<MemberHome> createState() => _MemberHomeState();
}

const _tabTitles = ['通话记录', '拨号', '电话本', '短信', '呼叫任务', '我的'];

class _MemberHomeState extends State<MemberHome> with WidgetsBindingObserver {
  late final DialController _dial;
  final _number = TextEditingController();
  var _tab = 1;
  bool _leaving = false;
  bool _incomingRouteScheduled = false;
  MaterialPageRoute<void>? _incomingRoute;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _dial = DialController(
      widget.api,
      widget.callMedia ?? NativeCallMedia(widget.api),
    );
    _dial.addListener(_scheduleIncomingRoute);
    _dial.start();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      unawaited(_dial.sync());
      unawaited(_dial.refreshAvailability());
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _dial.removeListener(_scheduleIncomingRoute);
    if (_incomingRoute case final route?) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (route.isActive) route.navigator?.removeRoute(route);
      });
    }
    _number.dispose();
    _dial.dispose();
    super.dispose();
  }

  void _scheduleIncomingRoute() {
    if (_incomingRouteScheduled) return;
    _incomingRouteScheduled = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      _incomingRouteScheduled = false;
      if (!mounted) return;
      final current = _incomingRoute;
      if (current != null) {
        if (!_dial.busy && _dial.incoming == null) {
          _incomingRoute = null;
          current.navigator?.removeRoute(current);
        }
        return;
      }
      if (_dial.busy || _dial.incoming == null) return;
      FocusManager.instance.primaryFocus?.unfocus();
      final route = MaterialPageRoute<void>(
        fullscreenDialog: true,
        builder: (_) => ListenableBuilder(
          listenable: _dial,
          builder: (context, _) {
            if (_dial.busy) return CallScreen(controller: _dial);
            final pending = _dial.incoming;
            return pending == null
                ? const Scaffold()
                : IncomingCallScreen(
                    caller: pending.peer,
                    submitting: _dial.incomingAction,
                    onAnswer: () => _answerIncoming(context, pending),
                    onReject: () => _rejectIncoming(context, pending),
                  );
          },
        ),
      );
      _incomingRoute = route;
      unawaited(Navigator.of(context, rootNavigator: true).push<void>(route));
    });
  }

  Future<void> _answerIncoming(BuildContext context, PhoneCall pending) async {
    final messenger = ScaffoldMessenger.of(context);
    await _dial.answer(pending);
    if (!mounted || !messenger.mounted) return;
    if (!_dial.busy &&
        _dial.incoming?.id == pending.id &&
        _dial.message.isNotEmpty) {
      messenger.showSnackBar(SnackBar(content: Text(_dial.message)));
    }
  }

  Future<void> _rejectIncoming(BuildContext context, PhoneCall pending) async {
    final messenger = ScaffoldMessenger.of(context);
    try {
      await _dial.reject(pending);
    } catch (error) {
      if (!mounted || !messenger.mounted) return;
      messenger.showSnackBar(
        SnackBar(content: Text(visibleError(error, '拒接失败'))),
      );
    }
  }

  void _backToDial(String number) {
    if (_dial.busy) return;
    _number.text = number;
    setState(() => _tab = 1);
  }

  Future<void> _dialTask(String id, String number) async {
    final messenger = ScaffoldMessenger.of(context);
    if (!_dial.canDial) {
      messenger.showSnackBar(const SnackBar(content: Text('当前暂无可用呼叫线路')));
      return;
    }
    var region = '';
    if (_dial.countryRouting && !number.startsWith('+')) {
      final selected = await showDialog<String>(
        context: context,
        builder: (context) => SimpleDialog(
          title: const Text('选择被叫号码地区'),
          children: [
            for (final country in _dial.dialCountries)
              SimpleDialogOption(
                onPressed: () => Navigator.pop(context, country.region),
                child: Text('${country.name} +${country.callingCode}'),
              ),
            SimpleDialogOption(
              onPressed: () => Navigator.pop(context),
              child: const Text('取消'),
            ),
          ],
        ),
      );
      if (selected == null || !mounted) return;
      region = selected;
    }
    await _dial.dial(number, taskItemID: id, taskRegion: region);
    if (mounted &&
        messenger.mounted &&
        !_dial.busy &&
        _dial.message.isNotEmpty) {
      messenger.showSnackBar(SnackBar(content: Text(_dial.message)));
    }
  }

  Future<void> _signOut() async {
    if (_leaving || _dial.busy) return;
    setState(() => _leaving = true);
    await widget.signOut();
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: _dial,
    builder: (context, _) => _dial.busy && _incomingRoute == null
        ? CallScreen(controller: _dial)
        : _buildTabs(),
  );

  Widget _buildTabs() {
    final body = switch (_tab) {
      0 => CallHistoryTab(
        api: widget.api,
        onNumber: _backToDial,
        playbackAllowed: _dial.incoming == null && !_dial.busy,
      ),
      1 => DialTab(controller: _dial, number: _number),
      2 => PhoneContactsTab(api: widget.api, onNumber: _backToDial),
      3 => SmsTab(api: widget.api),
      4 => CallTasksTab(
        key: PageStorageKey('call-tasks-${textOf(widget.user, 'id')}'),
        api: widget.api,
        onDial: _dialTask,
      ),
      _ => ListView(
        children: [
          ListTile(
            leading: const Icon(Icons.person_outline),
            title: Text(textOf(widget.user, 'username')),
            subtitle: Text(switch (textOf(widget.user, 'enterprise_role')) {
              'admin' => '企业管理员',
              'employee' => '企业员工',
              _ => '普通用户',
            }),
          ),
          const ListTile(
            leading: Icon(Icons.dns_outlined),
            title: Text('开发机'),
            subtitle: Text('sim-dev'),
          ),
          if (widget.checkForUpdates != null)
            ListTile(
              leading: const Icon(Icons.system_update),
              title: const Text('检查更新'),
              onTap: widget.checkForUpdates,
            ),
          ListTile(
            leading: const Icon(Icons.logout),
            title: const Text('退出登录'),
            enabled: !_leaving,
            onTap: _signOut,
          ),
        ],
      ),
    };
    final phoneTab = _tab == 0 || _tab == 1;
    final smsTab = _tab == 3;
    final compactDial = _tab == 1 && MediaQuery.sizeOf(context).height < 700;
    final title = _tabTitles[_tab];
    return Scaffold(
      backgroundColor: phoneTab || smsTab
          ? phoneScreenSurface(Theme.of(context).colorScheme)
          : null,
      appBar: smsTab
          ? null
          : AppBar(
              title: Text(title),
              toolbarHeight: compactDial ? 44 : null,
              backgroundColor: phoneTab
                  ? phoneScreenSurface(Theme.of(context).colorScheme)
                  : null,
            ),
      body: SafeArea(top: smsTab, child: body),
      bottomNavigationBar: NavigationBar(
        height: compactDial ? 64 : null,
        selectedIndex: _tab,
        onDestinationSelected: (index) => setState(() => _tab = index),
        destinations: const [
          NavigationDestination(icon: Icon(Icons.history), label: '通话记录'),
          NavigationDestination(icon: Icon(Icons.dialpad), label: '拨号'),
          NavigationDestination(
            icon: Icon(Icons.contacts_outlined),
            label: '电话本',
          ),
          NavigationDestination(icon: Icon(Icons.sms_outlined), label: '短信'),
          NavigationDestination(
            icon: Icon(Icons.assignment_outlined),
            label: '任务',
          ),
          NavigationDestination(icon: Icon(Icons.person_outline), label: '我的'),
        ],
      ),
    );
  }
}

class DialTab extends StatelessWidget {
  const DialTab({super.key, required this.controller, required this.number});

  final DialController controller;
  final TextEditingController number;

  String get _lineStatus => controller.otherCall
      ? '另一个终端有活动通话'
      : switch (controller.authorized) {
          true => '线路自动分配',
          false when controller.managed => '套餐线路不可用',
          false => '当前账号暂无外呼授权',
          null => '线路状态待确认',
        };

  void _key(String digit) {
    if (number.text.length < 29) number.text += digit;
  }

  Widget _callerSelector(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final lines = controller.boundLines;
    if (!controller.otherCall &&
        controller.authorized == true &&
        controller.managed &&
        lines.isNotEmpty) {
      final selected = controller.displayedNumber;
      final multiple = lines.length > 1;
      final countryAutomatic =
          controller.countryRouting && controller.automaticSelection;
      final label = Padding(
        padding: EdgeInsets.symmetric(
          horizontal: multiple ? 12 : 0,
          vertical: 4,
        ),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Flexible(
              child: Column(
                mainAxisSize: MainAxisSize.min,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    countryAutomatic ||
                            (multiple && controller.automaticSelection)
                        ? '自动主叫'
                        : '主叫号码',
                    style: theme.textTheme.bodySmall,
                  ),
                  FittedBox(
                    fit: BoxFit.scaleDown,
                    alignment: Alignment.centerLeft,
                    child: Text(
                      countryAutomatic
                          ? '按被叫国家选线'
                          : selected?.number ?? '暂无可用号码',
                      maxLines: 1,
                      style: theme.textTheme.bodyMedium?.copyWith(
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                  ),
                ],
              ),
            ),
            if (multiple) ...[
              const SizedBox(width: 4),
              const Icon(Icons.keyboard_arrow_down, size: 19),
            ],
          ],
        ),
      );
      if (!multiple) return label;

      return Material(
        color: phoneControlSurface(colors),
        shape: StadiumBorder(side: BorderSide(color: colors.outlineVariant)),
        clipBehavior: Clip.antiAlias,
        child: PopupMenuButton<String>(
          key: const Key('caller-line-selector'),
          tooltip: '选择主叫号码',
          enabled: !controller.busy,
          position: PopupMenuPosition.under,
          initialValue: controller.selectedNumberID,
          onSelected: controller.selectNumber,
          itemBuilder: (context) => [
            CheckedPopupMenuItem(
              value: '',
              checked: controller.selectedNumberID.isEmpty,
              child: Text(controller.countryRouting ? '按国家自动选择' : '自动轮询'),
            ),
            for (final line in lines)
              CheckedPopupMenuItem(
                value: line.id,
                checked: line.id == controller.selectedNumberID,
                child: Text(line.display),
              ),
          ],
          child: label,
        ),
      );
    }

    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        Flexible(child: Text(_lineStatus)),
        if (controller.authorized != true || controller.otherCall)
          IconButton(
            tooltip: '刷新线路状态',
            onPressed: () async {
              await controller.refreshAvailability();
              await controller.sync();
            },
            icon: const Icon(Icons.refresh, size: 19),
          ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final colors = Theme.of(context).colorScheme;
    return Center(
      child: ConstrainedBox(
        constraints: const BoxConstraints(maxWidth: 460),
        child: LayoutBuilder(
          builder: (context, constraints) {
            final compact = constraints.maxHeight < 490;
            final messageSpace = controller.message.isEmpty ? 0 : 40;
            final keySize = ((constraints.maxHeight - 218 - messageSpace) / 4)
                .clamp(44.0, 64.0)
                .toDouble();
            return Column(
              children: [
                Expanded(
                  child: ListView(
                    padding: const EdgeInsets.fromLTRB(20, 2, 20, 8),
                    children: [
                      Row(
                        children: [
                          Expanded(
                            child: Align(
                              alignment: Alignment.centerLeft,
                              child: _callerSelector(context),
                            ),
                          ),
                          if (controller.countryRouting &&
                              controller.dialCountries.isNotEmpty)
                            PopupMenuButton<String>(
                              tooltip: '选择被叫国家或地区',
                              enabled: !controller.busy,
                              initialValue: controller.destinationRegion,
                              onSelected: (region) {
                                if (region.isEmpty &&
                                    !number.text.startsWith('+')) {
                                  number.text = '+${number.text}';
                                }
                                controller.selectDestinationRegion(region);
                              },
                              itemBuilder: (context) => [
                                const PopupMenuItem(
                                  value: '',
                                  child: Text('+ 自动识别国际号码'),
                                ),
                                for (final country in controller.dialCountries)
                                  PopupMenuItem(
                                    value: country.region,
                                    child: Text(
                                      '${country.name} +${country.callingCode}',
                                    ),
                                  ),
                              ],
                              child: Padding(
                                padding: const EdgeInsets.all(8),
                                child: Text(
                                  controller.dialCountries
                                          .where(
                                            (country) =>
                                                country.region ==
                                                controller.destinationRegion,
                                          )
                                          .firstOrNull
                                          ?.name ??
                                      '被叫国家',
                                ),
                              ),
                            )
                          else
                            TextButton(
                              onPressed: () {
                                if (!number.text.startsWith('+')) {
                                  number.text = '+${number.text}';
                                }
                              },
                              child: const Text('+ 国际号码'),
                            ),
                        ],
                      ),
                      SizedBox(height: compact ? 3 : 5),
                      TextField(
                        key: const Key('callee'),
                        controller: number,
                        keyboardType: TextInputType.phone,
                        textAlign: TextAlign.center,
                        textDirection: TextDirection.ltr,
                        style: TextStyle(
                          fontSize: 26,
                          fontWeight: FontWeight.w500,
                          color: colors.onSurface,
                        ),
                        decoration: InputDecoration(
                          hintText: '输入被叫号码',
                          hintStyle: TextStyle(
                            fontSize: 18,
                            color: colors.onSurfaceVariant,
                          ),
                          isDense: compact,
                          contentPadding: EdgeInsets.symmetric(
                            vertical: compact ? 6 : 8,
                          ),
                          suffixIconConstraints: compact
                              ? const BoxConstraints(
                                  minWidth: 44,
                                  minHeight: 44,
                                )
                              : null,
                          enabledBorder: UnderlineInputBorder(
                            borderSide: BorderSide(
                              color: colors.outlineVariant,
                            ),
                          ),
                          suffixIcon: IconButton(
                            tooltip: '删除末位',
                            onPressed: () {
                              final text = number.text;
                              if (text.isNotEmpty) {
                                number.text = text.substring(
                                  0,
                                  text.length - 1,
                                );
                              }
                            },
                            icon: const Icon(Icons.backspace_outlined),
                          ),
                        ),
                      ),
                      if (controller.message.isNotEmpty)
                        Padding(
                          padding: const EdgeInsets.only(top: 10),
                          child: Text(
                            controller.message,
                            textAlign: TextAlign.center,
                            maxLines: 2,
                            overflow: TextOverflow.ellipsis,
                            style: TextStyle(color: colors.onSurfaceVariant),
                          ),
                        ),
                      SizedBox(height: compact ? 6 : 12),
                      PhoneKeypad(
                        keySize: keySize,
                        digitSize: 22,
                        rowSpacing: compact ? 6 : null,
                        onDigit: _key,
                        onLongZero: () => _key('+'),
                      ),
                    ],
                  ),
                ),
                Padding(
                  padding: EdgeInsets.only(top: 3, bottom: compact ? 5 : 10),
                  child: IconButton.filled(
                    key: const Key('dial-two-way'),
                    tooltip: '打电话',
                    style: IconButton.styleFrom(
                      backgroundColor: const Color(0xff176b45),
                      foregroundColor: Colors.white,
                      fixedSize: Size.square(keySize.clamp(52, 60).toDouble()),
                    ),
                    onPressed: controller.canDial
                        ? () {
                            FocusScope.of(context).unfocus();
                            unawaited(controller.dial(number.text));
                          }
                        : null,
                    icon: const Icon(Icons.call, size: 28),
                  ),
                ),
              ],
            );
          },
        ),
      ),
    );
  }
}

class PhoneContactsTab extends StatefulWidget {
  const PhoneContactsTab({
    super.key,
    required this.api,
    required this.onNumber,
  });

  final HideckApi api;
  final ValueChanged<String> onNumber;

  @override
  State<PhoneContactsTab> createState() => _PhoneContactsTabState();
}

class _PhoneContactsTabState extends State<PhoneContactsTab> {
  var _revision = 0;

  Future<void> _add() async {
    if (await showContactEditor(context, widget.api) && mounted) {
      setState(() => _revision++);
    }
  }

  @override
  Widget build(BuildContext context) => Column(
    children: [
      Align(
        alignment: Alignment.centerRight,
        child: Padding(
          padding: const EdgeInsets.fromLTRB(16, 8, 16, 4),
          child: FilledButton.icon(
            onPressed: _add,
            icon: const Icon(Icons.person_add_alt_1),
            label: const Text('添加联系人'),
          ),
        ),
      ),
      Expanded(
        child: AsyncList<PhoneContact>(
          key: ValueKey(_revision),
          load: widget.api.phoneContacts,
          empty: '暂无联系人',
          item: (context, contact) => ListTile(
            leading: const Icon(Icons.person_outline),
            title: Text(contact.name.isEmpty ? contact.number : contact.name),
            subtitle: contact.name.isEmpty ? null : Text(contact.number),
            trailing: IconButton(
              tooltip: '填入拨号盘',
              onPressed: () => widget.onNumber(contact.number),
              icon: const Icon(Icons.dialpad),
            ),
          ),
        ),
      ),
    ],
  );
}

enum _HistoryAction { details, dial, contact, closeRecording }

typedef _HistoryEntry = ({PhoneCall record, String? heading});

class CallHistoryTab extends StatefulWidget {
  const CallHistoryTab({
    super.key,
    required this.api,
    required this.onNumber,
    this.playbackAllowed = true,
  });

  final HideckApi api;
  final ValueChanged<String> onNumber;
  final bool playbackAllowed;

  @override
  State<CallHistoryTab> createState() => _CallHistoryTabState();
}

class _CallHistoryTabState extends State<CallHistoryTab> {
  static const _pageSize = 50;
  String? _recording;
  HistoryFilters _filters = emptyHistoryFilters;
  int _page = 0;
  int _revision = 0;
  int _request = 0;
  bool _hasMore = false;

  @override
  void didUpdateWidget(CallHistoryTab oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (!widget.playbackAllowed) _recording = null;
  }

  Future<List<_HistoryEntry>> _load() async {
    final request = ++_request;
    final result = await widget.api.historyPage(
      _filters.query,
      offset: _page * _pageSize,
    );
    if (mounted && request == _request) {
      setState(() => _hasMore = result.hasMore);
    }
    final today = DateUtils.dateOnly(DateTime.now());
    final yesterday = DateUtils.addDaysToDate(today, -1);
    final entries = <_HistoryEntry>[];
    DateTime? previousDay;
    for (final record in result.records) {
      final started = record.startedAt?.toLocal();
      final day = started == null ? null : DateUtils.dateOnly(started);
      final needsHeading = entries.isEmpty || day != previousDay;
      String? heading;
      if (needsHeading) {
        if (day == null) {
          heading = '日期未知';
        } else {
          final monthDay = '${day.month}月${day.day}日';
          heading = switch (day) {
            _ when day == today => '今天 · $monthDay',
            _ when day == yesterday => '昨天 · $monthDay',
            _ when day.year == today.year => monthDay,
            _ => '${day.year}年$monthDay',
          };
        }
      }
      entries.add((record: record, heading: heading));
      previousDay = day;
    }
    return entries;
  }

  void _changePage(int page) {
    _page = page;
    _recording = null;
    _hasMore = false;
    _revision++;
    _request++;
  }

  Future<void> _showFilters() async {
    final filters = await showDialog<HistoryFilters>(
      context: context,
      builder: (_) =>
          CallHistoryFiltersDialog(api: widget.api, initial: _filters),
    );
    if (!mounted || filters == null) return;
    setState(() {
      _filters = filters;
      _changePage(0);
    });
  }

  Future<void> _addContact(PhoneCall record) async {
    if (await showContactEditor(context, widget.api, fromCall: record) &&
        mounted) {
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('已保存到电话本')));
    }
  }

  void _showDetails(PhoneCall record) {
    final billing = record.billing;
    showDialog<void>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('通话详情'),
        content: SingleChildScrollView(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              SelectableText(record.peer.isEmpty ? '未知号码' : record.peer),
              const SizedBox(height: 12),
              if (record.sourceNumber.isNotEmpty)
                Text('本机号码  ${record.sourceNumber}'),
              if (billing != null && billing.finalized) ...[
                if (billing.plan.isNotEmpty) Text('套餐  ${billing.plan}'),
                Text('计费时长  ${billing.billedSeconds} 秒'),
                Text(
                  '通话费用  ¥${(billing.chargeCents / 100).toStringAsFixed(2)}',
                ),
              ] else
                const Text('暂无计费明细'),
              if (record.recordingName.isEmpty &&
                  record.recordingError.isNotEmpty)
                const Text('录音不可用'),
            ],
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('关闭'),
          ),
        ],
      ),
    );
  }

  Widget _historyItem(BuildContext context, _HistoryEntry entry) {
    final record = entry.record;
    final heading = entry.heading;
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final active = _recording == record.recordingName;
    final peer = record.peer.trim();
    return Column(
      key: ValueKey(record.id),
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        if (heading != null) ...[
          Padding(
            padding: const EdgeInsets.fromLTRB(2, 15, 0, 11),
            child: Text(
              heading,
              style: theme.textTheme.titleSmall?.copyWith(
                fontWeight: FontWeight.w600,
                color: colors.onSurfaceVariant,
              ),
            ),
          ),
          Divider(height: 1, color: colors.outlineVariant),
        ],
        _HistoryRow(
          record: record,
          onNumberTap: peer.isEmpty ? null : () => widget.onNumber(peer),
          trailing: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (record.recordingName.isNotEmpty && !active)
                IconButton(
                  tooltip: '播放录音',
                  onPressed: widget.playbackAllowed
                      ? () => setState(() => _recording = record.recordingName)
                      : null,
                  icon: const Icon(Icons.play_circle_outline),
                  color: colors.primary,
                ),
              PopupMenuButton<_HistoryAction>(
                tooltip: '通话操作',
                onSelected: (action) {
                  switch (action) {
                    case _HistoryAction.details:
                      _showDetails(record);
                    case _HistoryAction.dial:
                      widget.onNumber(peer);
                    case _HistoryAction.contact:
                      unawaited(_addContact(record));
                    case _HistoryAction.closeRecording:
                      setState(() => _recording = null);
                  }
                },
                itemBuilder: (_) => [
                  const PopupMenuItem(
                    value: _HistoryAction.details,
                    child: Text('通话详情'),
                  ),
                  if (peer.isNotEmpty) ...[
                    const PopupMenuItem(
                      value: _HistoryAction.contact,
                      child: Text('添加到电话本'),
                    ),
                    const PopupMenuItem(
                      value: _HistoryAction.dial,
                      child: Text('填入拨号盘'),
                    ),
                  ],
                  if (active)
                    const PopupMenuItem(
                      value: _HistoryAction.closeRecording,
                      child: Text('关闭录音播放器'),
                    ),
                ],
              ),
            ],
          ),
        ),
        if (active)
          Padding(
            padding: const EdgeInsetsDirectional.only(start: 46, bottom: 12),
            child: RecordingPlayer(
              key: ValueKey(record.recordingName),
              api: widget.api,
              record: record,
            ),
          ),
        Divider(height: 1, color: colors.outlineVariant),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final filtered = _filters.query.isNotEmpty;
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 17),
      child: Column(
        children: [
          Align(
            alignment: AlignmentDirectional.centerEnd,
            child: TextButton.icon(
              onPressed: _showFilters,
              icon: const Icon(Icons.filter_list),
              label: Text(filtered ? '筛选（已应用）' : '筛选'),
            ),
          ),
          Expanded(
            child: AsyncList<_HistoryEntry>(
              key: ValueKey(_revision),
              load: _load,
              empty: filtered ? '没有符合条件的通话' : '暂无通话记录',
              onRefresh: () => setState(() => _recording = null),
              item: _historyItem,
            ),
          ),
          if (_page > 0 || _hasMore)
            Row(
              mainAxisAlignment: MainAxisAlignment.end,
              children: [
                IconButton(
                  tooltip: '上一页',
                  icon: const Icon(Icons.chevron_left),
                  onPressed: _page == 0
                      ? null
                      : () => setState(() => _changePage(_page - 1)),
                ),
                Text('第 ${_page + 1} 页'),
                IconButton(
                  tooltip: '下一页',
                  icon: const Icon(Icons.chevron_right),
                  onPressed: _hasMore
                      ? () => setState(() => _changePage(_page + 1))
                      : null,
                ),
              ],
            ),
        ],
      ),
    );
  }
}

class _HistoryRow extends StatelessWidget {
  const _HistoryRow({
    required this.record,
    required this.onNumberTap,
    required this.trailing,
  });

  final PhoneCall record;
  final VoidCallback? onNumberTap;
  final Widget trailing;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final inbound = record.direction == 'inbound';
    final status = callResultLabel(record);
    final busy = hasBusyCallResult(record);
    final missed = inbound && (record.status == 'missed' || busy);
    final failed = missed || busy || status == '呼叫失败' || status == '通话中断';
    final duration = record.durationSeconds;
    final started = record.startedAt?.toLocal();
    final dateTime = started == null
        ? null
        : '${_twoDigits(started.hour)}:${_twoDigits(started.minute)}';
    final secondary = theme.textTheme.bodyMedium?.copyWith(
      color: colors.onSurfaceVariant,
    );
    final direction = switch (record.direction) {
      'inbound' => '来电',
      'outbound' => '呼出',
      _ => '',
    };

    return LayoutBuilder(
      builder: (context, constraints) {
        final compact =
            constraints.maxWidth < 331 ||
            MediaQuery.textScalerOf(context).scale(18) > 21;
        final time = dateTime == null ? null : Text(dateTime, style: secondary);
        return Padding(
          padding: const EdgeInsets.symmetric(vertical: 10),
          child: Row(
            children: [
              CircleAvatar(
                radius: 19,
                backgroundColor: phoneControlSurface(colors),
                child: Icon(
                  inbound ? Icons.call_received : Icons.call_made,
                  size: 22,
                  color: failed
                      ? colors.error
                      : colors.brightness == Brightness.dark
                      ? colors.primary
                      : const Color(0xff176b45),
                ),
              ),
              const SizedBox(width: 11),
              Expanded(
                child: Semantics(
                  button: onNumberTap != null,
                  hint: onNumberTap == null ? null : '填入拨号盘',
                  child: InkWell(
                    onTap: onNumberTap,
                    child: ConstrainedBox(
                      constraints: const BoxConstraints(minHeight: 48),
                      child: Column(
                        mainAxisAlignment: MainAxisAlignment.center,
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            record.peer.trim().isEmpty ? '未知号码' : record.peer,
                            maxLines: 1,
                            overflow: TextOverflow.ellipsis,
                            style: theme.textTheme.titleMedium?.copyWith(
                              color: onNumberTap == null
                                  ? null
                                  : colors.primary,
                              fontWeight: FontWeight.w600,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text.rich(
                            TextSpan(
                              style: secondary,
                              children: [
                                if (direction.isNotEmpty && !missed)
                                  TextSpan(text: '$direction · '),
                                TextSpan(
                                  text: missed && !busy
                                      ? '未接来电'
                                      : inbound &&
                                            status == '已结束' &&
                                            record.answeredAt != null
                                      ? '已接听'
                                      : status,
                                  style: failed
                                      ? TextStyle(color: colors.error)
                                      : null,
                                ),
                                if (record.answeredAt != null &&
                                    duration != null &&
                                    duration >= 0)
                                  TextSpan(
                                    text:
                                        ' · ${_twoDigits(duration ~/ 60)}:${_twoDigits(duration % 60)}',
                                  ),
                              ],
                            ),
                          ),
                          if (record.recordingName.isEmpty &&
                              record.recordingError.isNotEmpty)
                            Text('录音不可用', style: secondary),
                          if (compact && time != null) time,
                        ],
                      ),
                    ),
                  ),
                ),
              ),
              if (!compact && time != null)
                Padding(padding: const EdgeInsets.only(left: 5), child: time),
              trailing,
            ],
          ),
        );
      },
    );
  }
}

String _twoDigits(int value) => value.toString().padLeft(2, '0');

class AsyncList<T> extends StatefulWidget {
  const AsyncList({
    super.key,
    required this.load,
    required this.empty,
    required this.item,
    this.onRefresh,
  });

  final Future<List<T>> Function() load;
  final String empty;
  final Widget Function(BuildContext, T) item;
  final VoidCallback? onRefresh;

  @override
  State<AsyncList<T>> createState() => _AsyncListState<T>();
}

class _AsyncListState<T> extends State<AsyncList<T>> {
  late Future<List<T>> _items = widget.load();

  Future<void> _refresh() async {
    widget.onRefresh?.call();
    setState(() => _items = widget.load());
    await _items.catchError((Object _) => <T>[]);
  }

  @override
  Widget build(BuildContext context) => FutureBuilder<List<T>>(
    future: _items,
    builder: (context, snapshot) {
      if (snapshot.connectionState == ConnectionState.waiting &&
          !snapshot.hasData) {
        return const Center(child: CircularProgressIndicator());
      }
      final data = snapshot.data ?? <T>[];
      if (snapshot.hasError || data.isEmpty) {
        return Center(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              Text(
                snapshot.hasError
                    ? visibleError(snapshot.error!, '加载失败')
                    : widget.empty,
              ),
              TextButton(onPressed: _refresh, child: const Text('刷新')),
            ],
          ),
        );
      }
      return RefreshIndicator(
        onRefresh: _refresh,
        child: ListView.builder(
          itemCount: data.length,
          physics: const AlwaysScrollableScrollPhysics(),
          itemBuilder: (context, index) => widget.item(context, data[index]),
        ),
      );
    },
  );
}
