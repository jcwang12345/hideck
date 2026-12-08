// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'api.dart';
import 'dial_controller.dart' show visibleError;

class CallTasksTab extends StatefulWidget {
  const CallTasksTab({
    super.key,
    required this.api,
    required this.onDial,
    this.onStart,
    this.onStop,
    this.sequenceRunning = false,
  });

  final HideckApi api;
  final Future<void> Function(String id, String phone) onDial;
  final Future<void> Function(String date)? onStart;
  final VoidCallback? onStop;
  final bool sequenceRunning;

  @override
  State<CallTasksTab> createState() => _CallTasksTabState();
}

class _CallTasksTabState extends State<CallTasksTab> {
  static const _limit = 100;
  DateTime _date = DateUtils.dateOnly(
    DateTime.now().toUtc().add(const Duration(hours: 8)),
  );
  String _status = '';
  int _page = 0;
  bool _restored = false;
  late var _items = _load();

  String get _dateText => _date.toIso8601String().substring(0, 10);

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_restored) return;
    final saved = PageStorage.maybeOf(context)?.readState(context);
    if (saved case (DateTime date, String status, int page)) {
      _date = date;
      _status = status;
      _page = page;
    }
    _restored = true;
  }

  void _saveFilters() =>
      PageStorage.maybeOf(context)
          ?.writeState(context, (_date, _status, _page));

  Future<({List<JsonObject> items, bool more})> _load() =>
      widget.api.callTasks(_dateText, _status, _page * _limit);

  Future<void> _refresh() async {
    final next = _load();
    setState(() {
      _items = next;
    });
    try {
      await next;
    } catch (_) {
      // The FutureBuilder presents the error.
    }
  }

  Future<void> _pickDate() async {
    final date = await showDatePicker(
      context: context,
      firstDate: DateTime(2020),
      lastDate: DateTime(DateTime.now().year + 5),
      initialDate: _date,
    );
    if (!mounted || date == null) return;
    setState(() {
      _date = date;
      _page = 0;
      _items = _load();
      _saveFilters();
    });
  }

  void _goToPage(int page) => setState(() {
    _page = page;
    _items = _load();
    _saveFilters();
  });

  Future<void> _startSequence() async {
    await widget.onStart?.call(_dateText);
    if (mounted) await _refresh();
  }

  Future<void> _editNote(JsonObject task) async {
    var note = textOf(task, 'note');
    final value = await showDialog<String>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('呼叫备注'),
        content: TextFormField(
          initialValue: note,
          autofocus: true,
          minLines: 2,
          maxLines: 5,
          maxLength: 500,
          decoration: const InputDecoration(labelText: '备注'),
          onChanged: (value) => note = value,
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, note),
            child: const Text('保存'),
          ),
        ],
      ),
    );
    if (value == null || !mounted) return;
    try {
      await widget.api.updateCallTaskNote(textOf(task, 'id'), value);
      if (mounted) await _refresh();
    } catch (error) {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(SnackBar(content: Text(visibleError(error, '保存备注失败'))));
      }
    }
  }

  String _result(JsonObject task) => switch (textOf(task, 'result')) {
    'answered' => '已接通',
    'no_answer' => '无人接听',
    'hung_up' => '已挂断',
    'busy' => '对方忙线',
    'dialing' => '呼叫中',
    'failed' => '呼叫失败',
    _ => textOf(task, 'attempted_at').isEmpty ? '待呼叫' : '已呼叫',
  };

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: [
      if (widget.onStart != null)
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 8, 16, 4),
          child: FilledButton.icon(
            onPressed: widget.sequenceRunning ? widget.onStop : _startSequence,
            icon: Icon(
              widget.sequenceRunning
                  ? Icons.stop_circle_outlined
                  : Icons.play_arrow_rounded,
            ),
            label: Text(widget.sequenceRunning ? '停止连续呼叫' : '一键呼叫'),
          ),
        ),
      Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
        child: Wrap(
          crossAxisAlignment: WrapCrossAlignment.center,
          spacing: 12,
          children: [
            OutlinedButton.icon(
              onPressed: widget.sequenceRunning ? null : _pickDate,
              icon: const Icon(Icons.calendar_today_outlined, size: 17),
              label: Text(_dateText),
            ),
            DropdownButton<String>(
              value: _status,
              items: const [
                DropdownMenuItem(value: '', child: Text('全部状态')),
                DropdownMenuItem(value: 'pending', child: Text('待呼叫')),
                DropdownMenuItem(value: 'called', child: Text('已呼叫')),
              ],
              onChanged: (value) => setState(() {
                _status = value ?? '';
                _page = 0;
                _items = _load();
                _saveFilters();
              }),
            ),
            IconButton(
              onPressed: _refresh,
              tooltip: '刷新任务',
              icon: const Icon(Icons.refresh),
            ),
          ],
        ),
      ),
      Expanded(
        child: FutureBuilder<({List<JsonObject> items, bool more})>(
          future: _items,
          builder: (context, snapshot) {
            if (snapshot.connectionState == ConnectionState.waiting) {
              return const Center(child: CircularProgressIndicator());
            }
            if (snapshot.hasError) {
              return Center(
                child: TextButton(
                  onPressed: _refresh,
                  child: Text(visibleError(snapshot.error!, '任务加载失败，点击重试')),
                ),
              );
            }
            final page = snapshot.data;
            return Column(
              children: [
                Expanded(
                  child: RefreshIndicator(
                    onRefresh: _refresh,
                    child: ListView.builder(
                      physics: const AlwaysScrollableScrollPhysics(),
                      itemCount: page == null || page.items.isEmpty
                          ? 1
                          : page.items.length,
                      itemBuilder: (context, index) {
                        if (page == null || page.items.isEmpty) {
                          return const Padding(
                            padding: EdgeInsets.all(32),
                            child: Center(child: Text('这一天暂无符合条件的呼叫任务')),
                          );
                        }
                        final task = page.items[index];
                        final phone = textOf(task, 'phone');
                        final called = textOf(task, 'attempted_at').isNotEmpty;
                        final note = textOf(task, 'note');
                        return ListTile(
                          leading: Icon(
                            called
                                ? Icons.check_circle_outline
                                : Icons.schedule,
                          ),
                          title: Text(phone),
                          subtitle: Text(
                            [
                              '${textOf(task, 'external_id')} · ${_result(task)}',
                              if (note.isNotEmpty) note,
                            ].join('\n'),
                          ),
                          trailing: IconButton(
                            tooltip: '编辑备注',
                            onPressed: widget.sequenceRunning
                                ? null
                                : () => _editNote(task),
                            icon: Icon(
                              note.isEmpty
                                  ? Icons.note_add_outlined
                                  : Icons.edit_note_outlined,
                            ),
                          ),
                          onTap: widget.sequenceRunning
                              ? null
                              : () async {
                                  await widget.onDial(
                                    textOf(task, 'id'),
                                    phone,
                                  );
                                  if (mounted) await _refresh();
                                },
                        );
                      },
                    ),
                  ),
                ),
                if (_page > 0 || page?.more == true)
                  Row(
                    mainAxisAlignment: MainAxisAlignment.end,
                    children: [
                      IconButton(
                        tooltip: '上一页',
                        icon: const Icon(Icons.chevron_left),
                        onPressed: _page > 0
                            ? () => _goToPage(_page - 1)
                            : null,
                      ),
                      Text('第 ${_page + 1} 页'),
                      IconButton(
                        tooltip: '下一页',
                        icon: const Icon(Icons.chevron_right),
                        onPressed: page?.more == true
                            ? () => _goToPage(_page + 1)
                            : null,
                      ),
                    ],
                  ),
              ],
            );
          },
        ),
      ),
    ],
  );
}
