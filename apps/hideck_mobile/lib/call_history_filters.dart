// Match the Material API used by the rest of the app.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'api.dart';
import 'dial_controller.dart' show visibleError;

typedef HistoryFilters = ({
  String resourceType,
  String resource,
  String pool,
  String caller,
  DateTime? from,
  DateTime? to,
});

const HistoryFilters emptyHistoryFilters = (
  resourceType: 'device',
  resource: '',
  pool: '',
  caller: '',
  from: null,
  to: null,
);

extension HistoryFilterQuery on HistoryFilters {
  Map<String, String> get query => {
    if (resource.isNotEmpty) ...{
      'resource_type': resourceType,
      'resource_id': resource,
    },
    if (pool.isNotEmpty) 'pool_id': pool,
    if (caller.isNotEmpty) 'caller': caller,
    if (from != null) 'started_from': from!.toUtc().toIso8601String(),
    if (to != null) 'started_to': to!.toUtc().toIso8601String(),
  };
}

class CallHistoryFiltersDialog extends StatefulWidget {
  const CallHistoryFiltersDialog({
    super.key,
    required this.api,
    required this.initial,
  });

  final HideckApi api;
  final HistoryFilters initial;

  @override
  State<CallHistoryFiltersDialog> createState() =>
      _CallHistoryFiltersDialogState();
}

class _CallHistoryFiltersDialogState extends State<CallHistoryFiltersDialog> {
  static const _resourceTypes = {
    'device': '设备',
    'card': 'SIM 卡',
    'profile': 'eSIM 档案',
    'number': '号码资源',
  };
  late var _type = widget.initial.resourceType;
  late var _resource = widget.initial.resource;
  late var _pool = widget.initial.pool;
  late var _caller = widget.initial.caller;
  late var _from = widget.initial.from;
  late var _to = widget.initial.to;
  late var _options = widget.api.historyFilterOptions();

  Future<DateTime?> _pickTime(DateTime? current) async {
    final now = DateTime.now();
    final initial = current ?? now;
    final date = await showDatePicker(
      context: context,
      initialDate: initial,
      firstDate: DateTime(2000),
      lastDate: DateTime(now.year + 1, 12, 31),
    );
    if (!mounted || date == null) return null;
    final time = await showTimePicker(
      context: context,
      initialTime: TimeOfDay.fromDateTime(initial),
    );
    if (time == null) return null;
    return DateTime(date.year, date.month, date.day, time.hour, time.minute);
  }

  Widget _timeField(
    String label,
    DateTime? value,
    ValueChanged<DateTime?> onChanged,
  ) {
    final material = MaterialLocalizations.of(context);
    final text = value == null
        ? '不限'
        : '${material.formatCompactDate(value)} '
              '${material.formatTimeOfDay(TimeOfDay.fromDateTime(value))}';
    return ListTile(
      contentPadding: EdgeInsets.zero,
      dense: true,
      title: Text(label),
      subtitle: Text(text),
      onTap: () async {
        final selected = await _pickTime(value);
        if (mounted && selected != null) setState(() => onChanged(selected));
      },
      trailing: value != null
          ? IconButton(
              tooltip: '清空$label',
              onPressed: () => setState(() => onChanged(null)),
              icon: const Icon(Icons.close),
            )
          : const Icon(Icons.schedule),
    );
  }

  Widget _select(
    String label,
    String value,
    Map<String, String> choices,
    ValueChanged<String> onChanged,
  ) => InputDecorator(
    decoration: InputDecoration(labelText: label),
    child: DropdownButtonHideUnderline(
      child: DropdownButton<String>(
        isExpanded: true,
        value: choices.containsKey(value) ? value : '',
        items: [
          for (final entry in choices.entries)
            DropdownMenuItem(
              value: entry.key,
              child: Text(entry.value, overflow: TextOverflow.ellipsis),
            ),
        ],
        onChanged: (next) {
          if (next != null) setState(() => onChanged(next));
        },
      ),
    ),
  );

  Map<String, String> _choices(dynamic raw, String selected) => {
    '': '全部',
    if (selected.isNotEmpty) selected: selected,
    for (final row in objects(raw)) textOf(row, 'value'): textOf(row, 'label'),
  };

  @override
  Widget build(BuildContext context) {
    final from = _from;
    final to = _to;
    final invalid = from != null && to != null && !to.isAfter(from);
    return AlertDialog(
      title: const Text('筛选通话记录'),
      scrollable: true,
      content: SizedBox(
        width: 320,
        child: FutureBuilder<JsonObject>(
          future: _options,
          builder: (context, snapshot) {
            final options = snapshot.data;
            final resources = options?['resources'] as JsonObject?;
            return Column(
              mainAxisSize: MainAxisSize.min,
              children: [
                if (snapshot.connectionState == ConnectionState.waiting)
                  const LinearProgressIndicator(),
                if (snapshot.hasError) ...[
                  Text(visibleError(snapshot.error!, '筛选项加载失败')),
                  TextButton(
                    onPressed: () => setState(() {
                      _options = widget.api.historyFilterOptions();
                    }),
                    child: const Text('重试'),
                  ),
                ],
                if (options != null) ...[
                  _select('资源类型', _type, _resourceTypes, (value) {
                    _type = value;
                    _resource = '';
                  }),
                  _select(
                    '通话资源',
                    _resource,
                    _choices(resources?[_type], _resource),
                    (value) => _resource = value,
                  ),
                  _select(
                    '号码池',
                    _pool,
                    _choices(options['pools'], _pool),
                    (value) => _pool = value,
                  ),
                  _select(
                    '主叫号码',
                    _caller,
                    _choices(options['callers'], _caller),
                    (value) => _caller = value,
                  ),
                ],
                _timeField('开始时间（起）', from, (value) => _from = value),
                _timeField('开始时间（止，不含）', to, (value) => _to = value),
                if (invalid) const Text('截止时间必须晚于起始时间'),
              ],
            );
          },
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.pop(context, emptyHistoryFilters),
          child: const Text('清空'),
        ),
        FilledButton(
          onPressed: invalid
              ? null
              : () => Navigator.pop<HistoryFilters>(context, (
                  resourceType: _type,
                  resource: _resource,
                  pool: _pool,
                  caller: _caller,
                  from: from,
                  to: to,
                )),
          child: const Text('查询'),
        ),
      ],
    );
  }
}
