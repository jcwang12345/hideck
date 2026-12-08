import 'dart:async';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'api.dart';
import 'call_screen.dart' show phoneScreenSurface;

String _numberKey(String number) => number.replaceAll(RegExp(r'[\s().-]'), '');

String _displayNumber(String number) {
  final key = _numberKey(number);
  if (key.startsWith('+1') && key.length == 12 && _validRecipient(key)) {
    return '+1 ${key.substring(2, 5)} ${key.substring(5, 8)} ${key.substring(8)}';
  }
  return number;
}

bool _validRecipient(String number) =>
    RegExp(r'^(\+[1-9][0-9]{1,14}|[0-9]{2,20})$').hasMatch(number);

String _tail(String number) {
  final digits = _numberKey(number).replaceFirst('+', '');
  return digits.length > 4 ? digits.substring(digits.length - 4) : digits;
}

String _contactName(Map<String, String> contacts, String peer) =>
    contacts[_numberKey(peer)] ?? peer;

DateTime? _date(JsonObject item, String key) =>
    DateTime.tryParse(textOf(item, key))?.toLocal();

String _time(BuildContext context, DateTime? timestamp) => timestamp == null
    ? ''
    : MaterialLocalizations.of(context).formatTimeOfDay(
        TimeOfDay.fromDateTime(timestamp),
        alwaysUse24HourFormat: true,
      );

String _shortDate(BuildContext context, DateTime? timestamp) {
  if (timestamp == null) return '';
  final now = DateTime.now();
  if (DateUtils.isSameDay(now, timestamp)) return _time(context, timestamp);
  if (DateUtils.isSameDay(DateUtils.addDaysToDate(now, -1), timestamp)) {
    return '昨天';
  }
  return '${timestamp.month}月${timestamp.day}日';
}

String _day(DateTime? timestamp) {
  if (timestamp == null) return '';
  final date = '${timestamp.month}月${timestamp.day}日';
  return DateUtils.isSameDay(DateTime.now(), timestamp) ? '今天 · $date' : date;
}

String _sendError(Object error) {
  if (error is! ApiError) return '发送失败，请稍后重试';
  return switch (error.code) {
    'sms_rate_limited' => error.message.replaceAll('America/New_York', '美东时间'),
    'sms_marketing_blocked' ||
    'sms_reply_requires_inbound' ||
    'sms_purpose_required' => error.message,
    'sms_pool_forbidden' => '当前账号无权使用此发件号码',
    'sms_profile_inactive' ||
    'sms_profile_switching' ||
    'sms_device_offline' ||
    'sms_no_resource' => '此发件号码暂不可用',
    'sms_device_busy' => '此发件号码正在使用，请稍后重试',
    'sms_dispatch_unavailable' || 'sms_access_unavailable' => '短信服务暂不可用',
    _ => '发送失败，请检查号码后重试',
  };
}

const _gsmBasic =
    '@£\$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞÆæßÉ !"#¤%&\'()*+,-./0123456789:;<=>?¡'
    'ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà';
const _gsmExtended = '^{}\\[~]|€\f';

String smsLengthHint(String text) {
  if (text.isEmpty) return '0 字';
  final characters = text.runes.map(String.fromCharCode).toList();
  final gsm = characters.every(
    (char) => _gsmBasic.contains(char) || _gsmExtended.contains(char),
  );
  final widths = characters.map(
    (char) => gsm ? (_gsmExtended.contains(char) ? 2 : 1) : char.length,
  );
  var parts = 1;
  if (widths.fold(0, (total, width) => total + width) > (gsm ? 160 : 70)) {
    final capacity = gsm ? 153 : 67;
    var used = 0;
    for (final width in widths) {
      if (used + width > capacity) {
        parts++;
        used = 0;
      }
      used += width;
    }
  }
  return '${characters.length} 字 · $parts 条';
}

class _SmsThread {
  _SmsThread(JsonObject data)
    : iccid = textOf(data, 'iccid'),
      peer = textOf(data, 'peer'),
      localNumber = textOf(data, 'local_phone'),
      preview = textOf(data, 'last_content'),
      timestamp = _date(data, 'last_timestamp'),
      unread = (data['unread_count'] as num?)?.toInt() ?? 0;

  final String iccid;
  final String peer;
  final String localNumber;
  final String preview;
  final DateTime? timestamp;
  final int unread;

  bool belongsTo(SmsSender sender) =>
      localNumber.isNotEmpty &&
      _numberKey(localNumber) == _numberKey(sender.number);
}

class _SentSms {
  const _SentSms(this.peer, this.text, this.sender, this.result, this.started);

  final String peer;
  final String text;
  final SmsSender sender;
  final SmsSendResult result;
  final DateTime started;
}

class SmsTab extends StatefulWidget {
  const SmsTab({super.key, required this.api});

  final HideckApi api;

  @override
  State<SmsTab> createState() => _SmsTabState();
}

class _SmsTabState extends State<SmsTab> {
  final _search = TextEditingController();
  final _focus = FocusNode();
  List<_SmsThread>? _threads;
  List<SmsSender>? _senders;
  Map<String, String> _names = const {};
  String? _filter;
  bool _searching = false;
  bool _loading = false;
  bool _loadFailed = false;
  bool _sendersFailed = false;

  @override
  void initState() {
    super.initState();
    unawaited(_reload());
  }

  @override
  void dispose() {
    _focus.dispose();
    _search.dispose();
    super.dispose();
  }

  Future<void> _reload() async {
    if (!mounted || _loading) return;
    setState(() {
      _loading = true;
      _loadFailed = false;
      _sendersFailed = false;
    });
    await Future.wait([
      widget.api
          .smsContacts()
          .then((data) {
            if (mounted) {
              setState(
                () => _threads = data
                    .map(_SmsThread.new)
                    .where(
                      (thread) =>
                          thread.peer.isNotEmpty && thread.iccid.isNotEmpty,
                    )
                    .toList(growable: false),
              );
            }
          })
          .catchError((Object _) {
            if (mounted) setState(() => _loadFailed = true);
          }),
      widget.api
          .smsSenders()
          .then((senders) {
            if (!mounted) return;
            setState(() {
              _senders = senders;
              if (!senders.any((line) => line.id == _filter)) _filter = null;
            });
          })
          .catchError((Object _) {
            if (mounted) setState(() => _sendersFailed = true);
          }),
      widget.api
          .phoneContacts()
          .then((contacts) {
            if (!mounted) return;
            setState(
              () => _names = {
                for (final item in contacts)
                  if (item.name.isNotEmpty) _numberKey(item.number): item.name,
              },
            );
          })
          .catchError((Object _) {
            // Numbers remain visible when the address book is unavailable.
          }),
    ]);
    if (mounted) setState(() => _loading = false);
  }

  void _toggleSearch() {
    setState(() => _searching = !_searching);
    if (_searching) {
      _focus.requestFocus();
    } else {
      _focus.unfocus();
      _search.clear();
    }
  }

  Future<void> _openThread(_SmsThread thread) async {
    final lines = _sendersFailed ? const <SmsSender>[] : (_senders ?? const []);
    await Navigator.of(context).push<void>(
      MaterialPageRoute(
        builder: (_) => _SmsConversation(
          api: widget.api,
          title: _contactName(_names, thread.peer),
          thread: thread,
          sender: lines.where(thread.belongsTo).firstOrNull,
        ),
      ),
    );
    await _reload();
  }

  Future<void> _compose() async {
    final lines = _sendersFailed ? const <SmsSender>[] : (_senders ?? const []);
    final sent = await Navigator.of(context).push<_SentSms>(
      MaterialPageRoute(
        builder: (_) => _ComposeSms(
          api: widget.api,
          senders: lines,
          initialSender: lines
              .where((line) => line.id == _filter && line.available)
              .firstOrNull,
          loadFailed: _sendersFailed,
        ),
      ),
    );
    if (!mounted || sent == null) return;
    if (ModalRoute.of(context)?.isCurrent == true) {
      await Navigator.of(context).push<void>(
        MaterialPageRoute(
          builder: (_) => _SmsConversation(
            api: widget.api,
            title: _contactName(_names, sent.peer),
            sender: sent.sender,
            firstMessage: sent,
          ),
        ),
      );
    }
    await _reload();
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final allThreads = _threads ?? const <_SmsThread>[];
    final senders = (_senders ?? const <SmsSender>[])
        .where(
          (line) =>
              line.available ||
              allThreads.any((thread) => thread.belongsTo(line)),
        )
        .toList(growable: false);
    final selected = senders.where((line) => line.id == _filter).firstOrNull;
    final query = _search.text.trim().toLowerCase();
    final threads = allThreads
        .where((thread) {
          if (selected != null && !thread.belongsTo(selected)) return false;
          return query.isEmpty ||
              _contactName(_names, thread.peer).toLowerCase().contains(query) ||
              _numberKey(thread.peer.toLowerCase()).contains(_numberKey(query));
        })
        .toList(growable: false);
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 4, 12, 4),
          child: Row(
            children: [
              Expanded(child: Text('短信', style: theme.textTheme.titleLarge)),
              IconButton(
                tooltip: _searching ? '关闭搜索' : '搜索短信',
                icon: Icon(_searching ? Icons.close : Icons.search),
                onPressed: _toggleSearch,
              ),
            ],
          ),
        ),
        if (_searching)
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 12),
            child: TextField(
              controller: _search,
              focusNode: _focus,
              onChanged: (_) => setState(() {}),
              decoration: _smsInput(context, '搜索联系人或号码'),
            ),
          ),
        if (senders.length > 1)
          SizedBox(
            height: 50,
            child: ListView(
              scrollDirection: Axis.horizontal,
              padding: const EdgeInsets.symmetric(horizontal: 16),
              children: [
                _filterChip(context, '全部号码', null),
                for (final sender in senders)
                  _filterChip(context, '尾号 ${_tail(sender.number)}', sender.id),
              ],
            ),
          ),
        Expanded(
          child: RefreshIndicator(
            onRefresh: _reload,
            child: ListView(
              physics: const AlwaysScrollableScrollPhysics(),
              padding: const EdgeInsets.fromLTRB(16, 10, 16, 8),
              children: [
                if (_loadFailed)
                  _SmsNotice('加载短信失败', action: _reload, actionText: '重试')
                else if (_threads == null)
                  const _SmsNotice('正在加载短信…')
                else if (threads.isEmpty)
                  _SmsNotice(query.isEmpty ? '暂无短信会话' : '没有匹配的短信会话'),
                if (threads.isNotEmpty)
                  Divider(height: 1, color: colors.outlineVariant),
                for (final thread in threads) ...[
                  _SmsThreadRow(
                    thread: thread,
                    name: _contactName(_names, thread.peer),
                    showLine: selected == null && senders.length > 1,
                    onTap: () => _openThread(thread),
                  ),
                  Divider(height: 1, color: colors.outlineVariant),
                ],
              ],
            ),
          ),
        ),
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 12, 16, 18),
          child: SizedBox(
            width: double.infinity,
            child: FilledButton.icon(
              key: const Key('new-sms'),
              style: _smsButton(context),
              onPressed: _loading && _senders == null ? null : _compose,
              icon: const Icon(Icons.add),
              label: const Text('新建短信'),
            ),
          ),
        ),
      ],
    );
  }

  Widget _filterChip(BuildContext context, String label, String? id) => Padding(
    padding: const EdgeInsets.only(right: 6),
    child: ChoiceChip(
      label: Text(label),
      selected: _filter == id,
      showCheckmark: false,
      shape: const StadiumBorder(),
      onSelected: (_) => setState(() => _filter = id),
    ),
  );
}

class _SmsThreadRow extends StatelessWidget {
  const _SmsThreadRow({
    required this.thread,
    required this.name,
    required this.showLine,
    required this.onTap,
  });

  final _SmsThread thread;
  final String name;
  final bool showLine;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final muted = theme.textTheme.bodyMedium?.copyWith(
      color: colors.onSurfaceVariant,
    );
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: 19, horizontal: 4),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            CircleAvatar(
              backgroundColor: _smsTint(colors),
              foregroundColor: colors.onSecondaryContainer,
              child: const Icon(Icons.person_outline, size: 22),
            ),
            const SizedBox(width: 10),
            if (thread.unread > 0)
              Padding(
                padding: const EdgeInsets.only(top: 8, right: 8),
                child: Semantics(
                  label: '${thread.unread} 条未读',
                  child: DecoratedBox(
                    decoration: BoxDecoration(
                      color: colors.primary,
                      shape: BoxShape.circle,
                    ),
                    child: const SizedBox.square(dimension: 8),
                  ),
                ),
              ),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: theme.textTheme.titleMedium?.copyWith(
                      fontWeight: FontWeight.w600,
                    ),
                  ),
                  const SizedBox(height: 3),
                  Text(
                    thread.preview,
                    style: muted,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                  ),
                  if (showLine && thread.localNumber.isNotEmpty)
                    Text('尾号 ${_tail(thread.localNumber)}', style: muted),
                ],
              ),
            ),
            const SizedBox(width: 8),
            Text(_shortDate(context, thread.timestamp), style: muted),
          ],
        ),
      ),
    );
  }
}

class _ComposeSms extends StatefulWidget {
  const _ComposeSms({
    required this.api,
    required this.senders,
    required this.initialSender,
    required this.loadFailed,
  });

  final HideckApi api;
  final List<SmsSender> senders;
  final SmsSender? initialSender;
  final bool loadFailed;

  @override
  State<_ComposeSms> createState() => _ComposeSmsState();
}

class _ComposeSmsState extends State<_ComposeSms> {
  final _recipient = TextEditingController();
  final _message = TextEditingController();
  late final _available = widget.senders
      .where((line) => line.available)
      .toList();
  late SmsSender? _sender =
      widget.initialSender ??
      (_available.length == 1 ? _available.single : null);
  String _error = '';
  bool _sending = false;

  @override
  void dispose() {
    _recipient.dispose();
    _message.dispose();
    super.dispose();
  }

  Future<void> _pickContact() async {
    final selected = await showModalBottomSheet<PhoneContact>(
      context: context,
      isScrollControlled: true,
      builder: (_) => _SmsContactsPicker(api: widget.api),
    );
    if (!mounted || selected == null) return;
    setState(() {
      _recipient.text = _displayNumber(selected.number);
      _error = '';
    });
  }

  Future<void> _send() async {
    final sender = _sender;
    final phone = _numberKey(_recipient.text.trim());
    final text = _message.text.trim();
    if (_sending || sender == null || !_validRecipient(phone) || text.isEmpty) {
      return;
    }
    setState(() {
      _sending = true;
      _error = '';
    });
    final started = DateTime.now();
    try {
      final result = await widget.api.sendSms(sender, phone, text);
      if (!mounted) return;
      final route = ModalRoute.of<_SentSms>(context);
      if (route == null || !route.isActive) return;
      final sent = _SentSms(phone, text, sender, result, started);
      if (route.isCurrent) {
        route.navigator?.pop(sent);
      } else {
        route.navigator?.removeRoute(route, sent);
      }
    } catch (error) {
      if (mounted) {
        setState(() {
          _sending = false;
          _error = _sendError(error);
        });
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final number = _numberKey(_recipient.text.trim());
    final invalid = number.isNotEmpty && !_validRecipient(number);
    return PopScope(
      canPop: !_sending,
      child: Scaffold(
        backgroundColor: phoneScreenSurface(colors),
        appBar: _smsAppBar(context, '新建短信'),
        body: SafeArea(
          top: false,
          child: Column(
            children: [
              Expanded(
                child: ListView(
                  padding: const EdgeInsets.fromLTRB(16, 16, 16, 8),
                  children: [
                    Row(
                      children: [
                        const Text('收件人'),
                        const SizedBox(width: 12),
                        Expanded(
                          child: TextField(
                            key: const Key('sms-recipient'),
                            controller: _recipient,
                            enabled: !_sending,
                            keyboardType: TextInputType.phone,
                            autocorrect: false,
                            onChanged: (_) => setState(() => _error = ''),
                            decoration: _smsInput(
                              context,
                              '输入号码',
                              label: '收件人',
                            ),
                          ),
                        ),
                        TextButton(
                          onPressed: _sending ? null : _pickContact,
                          child: const Text('电话本'),
                        ),
                      ],
                    ),
                    if (invalid)
                      Padding(
                        padding: const EdgeInsets.only(top: 6),
                        child: Text(
                          '请输入有效的号码',
                          style: TextStyle(color: colors.error),
                        ),
                      ),
                    const SizedBox(height: 24),
                    DecoratedBox(
                      decoration: BoxDecoration(
                        color: _smsTint(colors),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Padding(
                        padding: const EdgeInsets.symmetric(horizontal: 12),
                        child: Row(
                          children: [
                            const Text('发件号码'),
                            const SizedBox(width: 12),
                            Expanded(
                              child: DropdownButtonHideUnderline(
                                child: DropdownButton<SmsSender>(
                                  key: const Key('sms-sender'),
                                  value: _sender,
                                  isExpanded: true,
                                  hint: const Text('选择号码'),
                                  items: [
                                    for (final line in _available)
                                      DropdownMenuItem(
                                        value: line,
                                        child: Text(
                                          _displayNumber(line.number),
                                          overflow: TextOverflow.ellipsis,
                                        ),
                                      ),
                                  ],
                                  onChanged: _sending || _available.isEmpty
                                      ? null
                                      : (line) {
                                          setState(() {
                                            _sender = line;
                                            _error = '';
                                          });
                                        },
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                    if (_available.isEmpty)
                      Padding(
                        padding: const EdgeInsets.only(top: 8),
                        child: Text(
                          widget.loadFailed
                              ? '无法加载发件号码，请返回后刷新'
                              : '当前没有可发送短信的号码',
                          style: theme.textTheme.bodySmall,
                        ),
                      ),
                    const SizedBox(height: 18),
                    const Divider(),
                    const SizedBox(height: 8),
                    const Text('短信内容'),
                    Text(
                      '发往美国号码的新建短信按营销规则处理。客服回复请从原会话发送。',
                      style: theme.textTheme.bodySmall,
                    ),
                    const SizedBox(height: 10),
                    TextField(
                      key: const Key('sms-draft'),
                      controller: _message,
                      enabled: !_sending,
                      minLines: 4,
                      maxLines: 8,
                      onChanged: (_) => setState(() => _error = ''),
                      decoration: _smsInput(
                        context,
                        '输入短信',
                        label: '短信内容',
                        tinted: true,
                      ),
                    ),
                    const SizedBox(height: 6),
                    Align(
                      alignment: Alignment.centerRight,
                      child: Text(
                        smsLengthHint(_message.text.trim()),
                        style: theme.textTheme.bodySmall,
                      ),
                    ),
                    if (_error.isNotEmpty) _SmsNotice(_error, error: true),
                  ],
                ),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 18),
                child: SizedBox(
                  width: double.infinity,
                  child: FilledButton(
                    key: const Key('sms-submit'),
                    style: _smsButton(context),
                    onPressed:
                        _sending ||
                            _sender == null ||
                            !_validRecipient(number) ||
                            _message.text.trim().isEmpty
                        ? null
                        : _send,
                    child: Text(_sending ? '发送中…' : '发送'),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _SmsContactsPicker extends StatefulWidget {
  const _SmsContactsPicker({required this.api});

  final HideckApi api;

  @override
  State<_SmsContactsPicker> createState() => _SmsContactsPickerState();
}

class _SmsContactsPickerState extends State<_SmsContactsPicker> {
  late Future<List<PhoneContact>> _contacts = widget.api.phoneContacts();

  @override
  Widget build(BuildContext context) => SafeArea(
    child: SizedBox(
      height: MediaQuery.sizeOf(context).height * .55,
      child: Column(
        children: [
          ListTile(
            title: const Text('选择联系人'),
            trailing: IconButton(
              tooltip: '关闭',
              icon: const Icon(Icons.close),
              onPressed: () => Navigator.pop(context),
            ),
          ),
          Expanded(
            child: FutureBuilder<List<PhoneContact>>(
              future: _contacts,
              builder: (context, snapshot) {
                if (snapshot.hasError) {
                  return _SmsNotice(
                    '加载电话本失败',
                    action: () =>
                        setState(() => _contacts = widget.api.phoneContacts()),
                    actionText: '重试',
                  );
                }
                if (!snapshot.hasData) return const _SmsNotice('正在加载电话本…');
                final contacts = snapshot.data!
                    .where((item) => _validRecipient(_numberKey(item.number)))
                    .toList();
                if (contacts.isEmpty) return const _SmsNotice('暂无可发送短信的联系人');
                return ListView.builder(
                  itemCount: contacts.length,
                  itemBuilder: (context, index) {
                    final contact = contacts[index];
                    return ListTile(
                      leading: const Icon(Icons.person_outline),
                      title: Text(
                        contact.name.isEmpty ? contact.number : contact.name,
                      ),
                      subtitle: Text(contact.number),
                      onTap: () => Navigator.pop(context, contact),
                    );
                  },
                );
              },
            ),
          ),
        ],
      ),
    ),
  );
}

class _SmsConversation extends StatefulWidget {
  const _SmsConversation({
    required this.api,
    required this.title,
    required this.sender,
    this.thread,
    this.firstMessage,
  });

  final HideckApi api;
  final String title;
  final SmsSender? sender;
  final _SmsThread? thread;
  final _SentSms? firstMessage;

  @override
  State<_SmsConversation> createState() => _SmsConversationState();
}

class _SmsConversationState extends State<_SmsConversation> {
  final _composer = TextEditingController();
  final _scroll = ScrollController();
  late _SmsThread? _thread = widget.thread;
  late final _recent = <_SentSms>[?widget.firstMessage];
  List<JsonObject> _messages = const [];
  bool _loading = false;
  bool _sending = false;
  bool _loadFailed = false;
  String _error = '';

  String get _peer => _thread?.peer ?? widget.firstMessage?.peer ?? '';
  bool get _canReply =>
      widget.sender?.available == true && _validRecipient(_numberKey(_peer));

  @override
  void initState() {
    super.initState();
    unawaited(_reload());
  }

  @override
  void dispose() {
    _composer.dispose();
    _scroll.dispose();
    super.dispose();
  }

  Future<void> _reload() async {
    if (_loading || !mounted) return;
    setState(() {
      _loading = true;
      _loadFailed = false;
    });
    try {
      var thread = _thread;
      final initial = widget.firstMessage;
      if (thread == null && initial != null) {
        final contacts = await widget.api.smsContacts();
        final destinations = {
          _numberKey(initial.peer),
          if (initial.result.destination.isNotEmpty)
            _numberKey(initial.result.destination),
        };
        thread = contacts
            .map(_SmsThread.new)
            .where(
              (item) =>
                  item.iccid.isNotEmpty &&
                  item.belongsTo(initial.sender) &&
                  destinations.contains(_numberKey(item.peer)),
            )
            .firstOrNull;
      }
      if (thread == null || !mounted) return;
      final messages = [
        ...await widget.api.smsThread(thread.iccid, thread.peer),
      ];
      if (!mounted) return;
      messages.sort((a, b) {
        final left = _date(a, 'timestamp')?.millisecondsSinceEpoch ?? 0;
        final right = _date(b, 'timestamp')?.millisecondsSinceEpoch ?? 0;
        return left != right
            ? left.compareTo(right)
            : ((a['id'] as num?)?.toInt() ?? 0).compareTo(
                (b['id'] as num?)?.toInt() ?? 0,
              );
      });
      final follow = !_scroll.hasClients || _scroll.position.extentAfter < 70;
      setState(() {
        _thread = thread;
        _messages = messages;
      });
      if (follow) _scrollToLatest();
      final unread = [
        for (final message in messages)
          if (message['type'] == 1 &&
              message['status'] == 0 &&
              message['id'] is int &&
              (message['id'] as int) > 0)
            message['id'] as int,
      ];
      if (unread.isNotEmpty && ModalRoute.of(context)?.isCurrent == true) {
        try {
          await widget.api.markSmsRead(thread.iccid, thread.peer, unread);
        } catch (_) {
          // Reading the thread remains useful even if read receipts can't be saved.
        }
      }
    } catch (_) {
      if (mounted) setState(() => _loadFailed = true);
    } finally {
      if (mounted) setState(() => _loading = false);
    }
  }

  void _scrollToLatest() {
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted && _scroll.hasClients) {
        _scroll.jumpTo(_scroll.position.maxScrollExtent);
      }
    });
  }

  Future<void> _reply() async {
    final sender = widget.sender;
    final text = _composer.text.trim();
    final peer = _numberKey(_peer);
    if (!_canReply || _sending || sender == null || text.isEmpty) return;
    setState(() {
      _sending = true;
      _error = '';
    });
    final started = DateTime.now();
    try {
      int? replyToId;
      for (final message in _messages.reversed) {
        if (message['type'] == 1 && message['id'] is int) {
          replyToId = message['id'] as int;
          break;
        }
      }
      final result = await widget.api.sendSms(
        sender,
        peer,
        text,
        reply: true,
        replyToId: replyToId,
      );
      if (!mounted) return;
      setState(() {
        _composer.clear();
        _recent.add(_SentSms(peer, text, sender, result, started));
      });
      _scrollToLatest();
      await _reload();
    } catch (error) {
      if (mounted) setState(() => _error = _sendError(error));
    } finally {
      if (mounted) setState(() => _sending = false);
    }
  }

  List<Widget> _bubbles(BuildContext context) {
    final rendered = <Widget>[];
    final remaining = [..._recent];
    DateTime? day;
    void add(DateTime? timestamp, Widget bubble) {
      if (timestamp != null && !DateUtils.isSameDay(day, timestamp)) {
        day = timestamp;
        rendered.add(
          Padding(
            padding: const EdgeInsets.only(top: 6, bottom: 14),
            child: Text(
              _day(timestamp),
              style: Theme.of(context).textTheme.titleSmall,
            ),
          ),
        );
      }
      rendered.add(bubble);
    }

    for (final message in _messages) {
      final outgoing = message['type'] == 2;
      final timestamp = _date(message, 'timestamp');
      final content = textOf(message, 'content');
      final matched = outgoing
          ? remaining.indexWhere(
              (recent) =>
                  timestamp != null &&
                  timestamp.isAfter(
                    recent.started.subtract(const Duration(seconds: 2)),
                  ) &&
                  timestamp.isBefore(
                    recent.started.add(const Duration(minutes: 2)),
                  ) &&
                  recent.text == content,
            )
          : -1;
      final local = matched >= 0 ? remaining.removeAt(matched) : null;
      final state = outgoing
          ? switch (message['status']) {
              4 => '发送结果待确认',
              3 => '发送失败',
              2 =>
                local?.result.status == SmsSubmission.uncertain
                    ? '发送结果待确认'
                    : '已提交',
              _ => '发送结果待确认',
            }
          : '';
      add(
        timestamp,
        _SmsBubble(
          text: content,
          outgoing: outgoing,
          timestamp: timestamp,
          state: state,
        ),
      );
    }
    for (final item in remaining) {
      add(
        item.started,
        _SmsBubble(
          text: item.text,
          outgoing: true,
          timestamp: item.started,
          state: switch (item.result.status) {
            SmsSubmission.uncertain => '发送结果待确认',
            SmsSubmission.submitted => '已提交',
            SmsSubmission.queued =>
              item.result.notice.isEmpty ? '短信已排队' : item.result.notice,
          },
        ),
      );
    }
    return rendered;
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final bubbles = _bubbles(context);
    final local = _thread?.localNumber;
    return PopScope(
      canPop: !_sending,
      child: Scaffold(
        backgroundColor: phoneScreenSurface(colors),
        appBar: _smsAppBar(
          context,
          widget.title,
          subtitle: widget.title == _peer ? '' : _displayNumber(_peer),
        ),
        body: SafeArea(
          top: false,
          child: Column(
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 8, 16, 8),
                child: DecoratedBox(
                  decoration: BoxDecoration(
                    color: _smsTint(colors),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 14,
                      vertical: 13,
                    ),
                    child: Row(
                      mainAxisAlignment: MainAxisAlignment.spaceBetween,
                      children: [
                        const Text('发件号码'),
                        const SizedBox(width: 10),
                        Flexible(
                          child: Text(
                            _displayNumber(
                              widget.sender?.number ??
                                  (local?.isNotEmpty == true ? local! : '未知'),
                            ),
                            overflow: TextOverflow.ellipsis,
                            textAlign: TextAlign.end,
                          ),
                        ),
                      ],
                    ),
                  ),
                ),
              ),
              const Padding(
                padding: EdgeInsets.symmetric(horizontal: 16),
                child: Divider(),
              ),
              Expanded(
                child: RefreshIndicator(
                  onRefresh: _reload,
                  child: bubbles.isEmpty
                      ? ListView(
                          physics: const AlwaysScrollableScrollPhysics(),
                          padding: const EdgeInsets.symmetric(horizontal: 16),
                          children: [
                            if (_loadFailed)
                              _SmsNotice(
                                '加载会话失败',
                                action: _reload,
                                actionText: '重试',
                              )
                            else
                              _SmsNotice(_loading ? '正在加载短信…' : '暂无短信'),
                          ],
                        )
                      : ListView(
                          controller: _scroll,
                          physics: const AlwaysScrollableScrollPhysics(),
                          padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
                          children: [
                            ...bubbles,
                            if (_loadFailed)
                              _SmsNotice(
                                '加载会话失败',
                                action: _reload,
                                actionText: '重试',
                              ),
                          ],
                        ),
                ),
              ),
              if (!_canReply)
                Padding(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 16,
                    vertical: 6,
                  ),
                  child: Text(
                    _validRecipient(_numberKey(_peer))
                        ? '此会话的发件号码暂不可用'
                        : '此号码暂不支持回复',
                    style: theme.textTheme.bodySmall,
                  ),
                ),
              if (_error.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 16),
                  child: _SmsNotice(_error, error: true),
                ),
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 16),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.end,
                  children: [
                    Expanded(
                      child: TextField(
                        key: const Key('sms-reply-draft'),
                        controller: _composer,
                        enabled: _canReply && !_sending,
                        minLines: 1,
                        maxLines: 4,
                        onChanged: (_) => setState(() => _error = ''),
                        decoration: _smsInput(context, '输入短信', tinted: true),
                      ),
                    ),
                    const SizedBox(width: 10),
                    FilledButton(
                      key: const Key('sms-reply'),
                      style: _smsButton(context),
                      onPressed:
                          !_canReply ||
                              _sending ||
                              _composer.text.trim().isEmpty
                          ? null
                          : _reply,
                      child: Text(_sending ? '发送中…' : '发送'),
                    ),
                  ],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _SmsBubble extends StatelessWidget {
  const _SmsBubble({
    required this.text,
    required this.outgoing,
    required this.timestamp,
    required this.state,
  });

  final String text;
  final bool outgoing;
  final DateTime? timestamp;
  final String state;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final uncertain = state == '发送结果待确认';
    final style = theme.textTheme.bodySmall?.copyWith(
      color: colors.onSurfaceVariant,
    );
    final color = state == '发送失败' ? colors.error : colors.onSurfaceVariant;
    final time = _time(context, timestamp);
    return LayoutBuilder(
      builder: (context, constraints) => Padding(
        padding: const EdgeInsets.only(bottom: 16),
        child: Align(
          alignment: outgoing ? Alignment.centerRight : Alignment.centerLeft,
          child: ConstrainedBox(
            constraints: BoxConstraints(maxWidth: constraints.maxWidth * .84),
            child: Column(
              crossAxisAlignment: outgoing
                  ? CrossAxisAlignment.end
                  : CrossAxisAlignment.start,
              children: [
                DecoratedBox(
                  decoration: BoxDecoration(
                    color: outgoing
                        ? colors.secondaryContainer
                        : colors.surfaceContainerHigh,
                    borderRadius: BorderRadius.circular(15),
                  ),
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 14,
                      vertical: 10,
                    ),
                    child: SelectableText(
                      text,
                      style: theme.textTheme.bodyLarge,
                    ),
                  ),
                ),
                const SizedBox(height: 4),
                if (uncertain) ...[
                  Row(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Icon(
                        Icons.schedule,
                        size: 16,
                        color: colors.brightness == Brightness.dark
                            ? const Color(0xffffc36b)
                            : const Color(0xff995900),
                      ),
                      const SizedBox(width: 6),
                      Flexible(child: Text(state, style: style)),
                    ],
                  ),
                  Text('请勿重复发送', style: style),
                ] else if (time.isNotEmpty || state.isNotEmpty)
                  Text(
                    [
                      if (time.isNotEmpty) time,
                      if (state.isNotEmpty) state,
                    ].join(' · '),
                    style: style?.copyWith(color: color),
                  ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

class _SmsNotice extends StatelessWidget {
  const _SmsNotice(
    this.label, {
    this.action,
    this.actionText,
    this.error = false,
  });

  final String label;
  final VoidCallback? action;
  final String? actionText;
  final bool error;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 12),
      child: Column(
        children: [
          Text(
            label,
            textAlign: TextAlign.center,
            style: TextStyle(
              color: error
                  ? theme.colorScheme.error
                  : theme.colorScheme.onSurfaceVariant,
            ),
          ),
          if (action != null && actionText != null)
            TextButton(onPressed: action, child: Text(actionText!)),
        ],
      ),
    );
  }
}

Color _smsTint(ColorScheme colors) => colors.brightness == Brightness.dark
    ? colors.surfaceContainerHigh
    : const Color(0xffe2edf5);

InputDecoration _smsInput(
  BuildContext context,
  String hint, {
  String? label,
  bool tinted = false,
}) {
  final colors = Theme.of(context).colorScheme;
  final border = OutlineInputBorder(
    borderRadius: BorderRadius.circular(13),
    borderSide: BorderSide(color: colors.outlineVariant),
  );
  return InputDecoration(
    hintText: hint.isEmpty ? null : hint,
    labelText: label,
    floatingLabelBehavior: FloatingLabelBehavior.never,
    isDense: true,
    filled: tinted,
    fillColor: tinted ? _smsTint(colors) : null,
    contentPadding: const EdgeInsets.symmetric(horizontal: 12, vertical: 13),
    border: border,
    enabledBorder: border,
    disabledBorder: border,
  );
}

ButtonStyle _smsButton(BuildContext context) => FilledButton.styleFrom(
  minimumSize: const Size(0, 52),
  textStyle: Theme.of(context).textTheme.labelLarge,
  shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(15)),
);

AppBar _smsAppBar(BuildContext context, String title, {String subtitle = ''}) {
  final theme = Theme.of(context);
  return AppBar(
    toolbarHeight: subtitle.isEmpty ? 56 : 68,
    titleSpacing: 4,
    backgroundColor: phoneScreenSurface(theme.colorScheme),
    title: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text(
          title,
          maxLines: 1,
          overflow: TextOverflow.ellipsis,
          style: theme.textTheme.titleLarge,
        ),
        if (subtitle.isNotEmpty)
          Text(subtitle, style: theme.textTheme.bodyMedium),
      ],
    ),
  );
}
