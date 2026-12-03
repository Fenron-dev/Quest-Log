import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/api/api_client.dart';
import 'connection_state.dart';

/// Asks for server address, username and password and signs in. Pops with
/// true after a successful sign-in. The password is not stored.
class SignInDialog extends ConsumerStatefulWidget {
  const SignInDialog({super.key, required this.account});

  /// The last sign-in, to prefill address and username.
  final ServerAccount account;

  @override
  ConsumerState<SignInDialog> createState() => _SignInDialogState();
}

class _SignInDialogState extends ConsumerState<SignInDialog> {
  late final _server = TextEditingController(
    text: widget.account.server?.toString() ?? '',
  );
  late final _user = TextEditingController(text: widget.account.username ?? '');
  final _password = TextEditingController();
  String? _error;
  bool _busy = false;

  @override
  void dispose() {
    _server.dispose();
    _user.dispose();
    _password.dispose();
    super.dispose();
  }

  Future<void> _submit() async {
    if (_busy) return;
    final server = normalizeServerUrl(_server.text);
    final user = _user.text.trim();
    final password = _password.text;
    if (server == null) {
      setState(
        () => _error =
            'Bitte die https-Adresse des Servers eingeben, '
            'z. B. https://questlog.example.com.',
      );
      return;
    }
    if (user.isEmpty || password.isEmpty) {
      setState(() => _error = 'Bitte Benutzername und Passwort eingeben.');
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      await ref
          .read(connectionProvider.notifier)
          .signIn(server, user, password);
      if (mounted) Navigator.pop(context, true);
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = false;
        _error = apiErrorText(e);
      });
    }
  }

  InputDecoration _deco(String label, {String? hint}) => InputDecoration(
    labelText: label,
    hintText: hint,
    border: const OutlineInputBorder(),
  );

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return AlertDialog(
      title: const Text('Am Server anmelden'),
      content: SingleChildScrollView(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            TextField(
              controller: _server,
              keyboardType: TextInputType.url,
              autocorrect: false,
              enableSuggestions: false,
              decoration: _deco(
                'Server-Adresse',
                hint: 'https://questlog.example.com',
              ),
            ),
            const SizedBox(height: 12),
            TextField(
              controller: _user,
              autocorrect: false,
              enableSuggestions: false,
              decoration: _deco('Benutzername'),
            ),
            const SizedBox(height: 12),
            TextField(
              controller: _password,
              obscureText: true,
              autocorrect: false,
              enableSuggestions: false,
              decoration: _deco('Passwort'),
              onSubmitted: (_) => _submit(),
            ),
            if (_error != null)
              Padding(
                padding: const EdgeInsets.only(top: 12),
                child: Text(
                  _error!,
                  style: TextStyle(color: theme.colorScheme.error),
                ),
              ),
            const SizedBox(height: 12),
            Text(
              'Das Passwort wird nicht gespeichert. Die App merkt sich nur '
              'die Anmeldung, und zwar im sicheren Speicher des Geräts.',
              style: theme.textTheme.bodySmall,
            ),
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: _busy ? null : () => Navigator.pop(context, false),
          child: const Text('Abbrechen'),
        ),
        FilledButton(
          onPressed: _busy ? null : _submit,
          child: _busy
              ? const SizedBox.square(
                  dimension: 18,
                  child: CircularProgressIndicator(strokeWidth: 2),
                )
              : const Text('Anmelden'),
        ),
      ],
    );
  }
}
