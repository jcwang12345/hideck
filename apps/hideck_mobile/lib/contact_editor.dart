import 'dart:async';

// Keep the same Material API as the rest of the Android app.
// ignore: deprecated_member_use
import 'package:flutter/material.dart';

import 'api.dart';
import 'dial_controller.dart';

Future<bool> showContactEditor(
  BuildContext context,
  HideckApi api, {
  PhoneCall? fromCall,
}) async =>
    await showDialog<bool>(
      context: context,
      builder: (_) => _ContactEditor(api: api, fromCall: fromCall),
    ) ??
    false;

class _ContactEditor extends StatefulWidget {
  const _ContactEditor({required this.api, this.fromCall});

  final HideckApi api;
  final PhoneCall? fromCall;

  @override
  State<_ContactEditor> createState() => _ContactEditorState();
}

class _ContactEditorState extends State<_ContactEditor> {
  final _form = GlobalKey<FormState>();
  final _name = TextEditingController();
  final _note = TextEditingController();
  late final TextEditingController _number;
  bool _saving = false;
  bool _nameEdited = false;
  bool _noteEdited = false;
  String _error = '';

  String get _deviceId => widget.fromCall?.deviceId ?? '';

  @override
  void initState() {
    super.initState();
    _number = TextEditingController(text: widget.fromCall?.peer.trim());
    if (_number.text.isNotEmpty) unawaited(_loadExisting(_number.text));
  }

  Future<void> _loadExisting(String number) async {
    try {
      final contact = await widget.api.lookupContact(number, _deviceId);
      if (!mounted || _saving || _number.text != number) return;
      if (!_nameEdited) _name.text = contact.name;
      if (!_noteEdited) _note.text = contact.note;
    } on Exception {
      // Existing contact details are optional when lookup is unavailable.
    }
  }

  Future<void> _save() async {
    if (_saving || !_form.currentState!.validate()) return;
    setState(() {
      _saving = true;
      _error = '';
    });
    try {
      await widget.api.saveContact(
        name: _name.text.trim(),
        number: _number.text.trim(),
        deviceId: _deviceId,
        note: _noteEdited ? _note.text.trim() : null,
      );
      if (mounted) _close(true);
    } catch (error) {
      if (!mounted) return;
      if (error is ApiError && error.status == 401) {
        _close(false);
        return;
      }
      setState(() {
        _saving = false;
        _error = visibleError(error, '保存联系人失败');
      });
    }
  }

  void _close(bool saved) {
    final route = ModalRoute.of<bool>(context);
    if (route == null || !route.isActive) return;
    final navigator = route.navigator!;
    if (route.isCurrent) {
      navigator.pop(saved);
    } else {
      // A full-screen call may have opened above the form during the request.
      navigator.removeRoute(route, saved);
    }
  }

  @override
  void dispose() {
    _name.dispose();
    _note.dispose();
    _number.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => PopScope(
    canPop: !_saving,
    child: AlertDialog(
      title: const Text('添加联系人'),
      scrollable: true,
      content: Form(
        key: _form,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            TextFormField(
              key: const Key('contact-name'),
              controller: _name,
              enabled: !_saving,
              decoration: const InputDecoration(labelText: '姓名'),
              textInputAction: TextInputAction.next,
              onChanged: (_) => _nameEdited = true,
              validator: (value) =>
                  value?.trim().isNotEmpty == true ? null : '请输入姓名',
            ),
            const SizedBox(height: 12),
            TextFormField(
              key: const Key('contact-number'),
              controller: _number,
              enabled: !_saving,
              decoration: const InputDecoration(labelText: '电话号码'),
              keyboardType: TextInputType.phone,
              textInputAction: TextInputAction.next,
              onChanged: (_) {
                if (!_noteEdited) _note.clear();
              },
              validator: (value) =>
                  value?.trim().isNotEmpty == true ? null : '请输入电话号码',
            ),
            const SizedBox(height: 12),
            TextFormField(
              key: const Key('contact-note'),
              controller: _note,
              enabled: !_saving,
              decoration: const InputDecoration(labelText: '备注（选填）'),
              keyboardType: TextInputType.multiline,
              minLines: 1,
              maxLines: 3,
              onChanged: (_) => _noteEdited = true,
            ),
            if (_error.isNotEmpty) ...[
              const SizedBox(height: 12),
              Text(
                _error,
                style: TextStyle(color: Theme.of(context).colorScheme.error),
              ),
            ],
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: _saving ? null : () => _close(false),
          child: const Text('取消'),
        ),
        FilledButton(
          onPressed: _saving ? null : _save,
          child: Text(_saving ? '正在保存' : '保存'),
        ),
      ],
    ),
  );
}
