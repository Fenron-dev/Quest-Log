import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../../core/api/api_client.dart';
import '../../core/database/database_provider.dart';
import '../../core/ui/formatting.dart';
import '../customers/data/customers_repository.dart';
import '../itflow/itflow_api.dart';
import '../itflow/itflow_bookings.dart';
import '../itflow/itflow_bookings_screen.dart';
import '../itflow/itflow_links.dart';
import '../itflow/itflow_tickets_screen.dart';
import '../time/gap_fill_sheet.dart' show formatTime;
import 'connection_state.dart';
import 'sign_in_dialog.dart';

void _snack(BuildContext context, String text) {
  if (!context.mounted) return;
  ScaffoldMessenger.of(context)
    ..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(text)));
}

/// "Verbindungen" in the settings: sign-in at the Quest-Log server and the
/// state of the ITFlow connection.
class ConnectionsSection extends ConsumerWidget {
  const ConnectionsSection({super.key});

  Future<void> _signIn(
    BuildContext context,
    WidgetRef ref,
    ServerAccount account,
  ) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (_) => SignInDialog(account: account),
    );
    if (ok != true || !context.mounted) return;
    final name = ref.read(connectionProvider).value?.username ?? '';
    _snack(context, 'Angemeldet als $name.');
  }

  Future<void> _signOut(BuildContext context, WidgetRef ref) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (dialog) => AlertDialog(
        title: const Text('Abmelden?'),
        content: const Text(
          'Die App meldet sich vom Server ab. Deine Daten auf diesem Gerät '
          'bleiben erhalten.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dialog, false),
            child: const Text('Abbrechen'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dialog, true),
            child: const Text('Abmelden'),
          ),
        ],
      ),
    );
    if (ok != true) return;
    await ref.read(connectionProvider.notifier).signOut();
    if (context.mounted) _snack(context, 'Abgemeldet.');
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final textTheme = Theme.of(context).textTheme;
    final connection = ref.watch(connectionProvider);
    final account = connection.value;
    final Widget serverTile;
    if (account == null) {
      serverTile = const ListTile(
        contentPadding: EdgeInsets.zero,
        leading: Icon(Icons.dns_outlined),
        title: Text('Quest-Log-Server'),
        subtitle: Text('Wird geladen …'),
      );
    } else if (account.signedIn) {
      serverTile = ListTile(
        contentPadding: EdgeInsets.zero,
        leading: const Icon(Icons.dns_outlined),
        title: const Text('Quest-Log-Server'),
        subtitle: Text(
          'Angemeldet als ${account.username} · ${account.server?.host}',
        ),
        trailing: TextButton(
          onPressed: () => _signOut(context, ref),
          child: const Text('Abmelden'),
        ),
      );
    } else {
      serverTile = ListTile(
        contentPadding: EdgeInsets.zero,
        leading: const Icon(Icons.dns_outlined),
        title: const Text('Quest-Log-Server'),
        subtitle: const Text('Nicht angemeldet. Nötig für ITFlow.'),
        trailing: FilledButton.tonal(
          onPressed: () => _signIn(context, ref, account),
          child: const Text('Anmelden'),
        ),
      );
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Text('Verbindungen', style: textTheme.titleMedium),
        serverTile,
        if (account?.signedIn == true) const _ItflowTiles(),
      ],
    );
  }
}

/// ITFlow status with a button to sync now, and the way to the tickets.
class _ItflowTiles extends ConsumerWidget {
  const _ItflowTiles();

  Future<void> _sync(BuildContext context, WidgetRef ref) async {
    try {
      final started = await ref.read(itflowApiProvider).requestSync();
      if (!context.mounted) return;
      _snack(
        context,
        started
            ? 'Abgleich gestartet. Der Stand aktualisiert sich gleich.'
            : 'Der Abgleich läuft schon oder lief eben erst. Bitte in einer '
                  'Minute erneut versuchen.',
      );
      ref.invalidate(itflowStatusProvider);
    } catch (e) {
      if (context.mounted) _snack(context, apiErrorText(e));
    }
  }

  /// Creates local customers for ITFlow clients that have none and links
  /// customers with the same name, after asking.
  Future<void> _importClients(BuildContext context, WidgetRef ref) async {
    final ClientImportPlan plan;
    try {
      final clients = await ref.read(itflowApiProvider).clients();
      final customers = await ref
          .read(customersRepositoryProvider)
          .watchCustomers()
          .first;
      plan = planClientImport(customers, clients);
    } catch (e) {
      if (context.mounted) _snack(context, apiErrorText(e));
      return;
    }
    if (!context.mounted) return;
    if (plan.isEmpty) {
      _snack(context, 'Alle ITFlow-Kunden sind schon da.');
      return;
    }
    String names(Iterable<String> all) {
      final list = all.toList();
      return list.length <= 8
          ? list.join(', ')
          : '${list.take(8).join(', ')} und ${list.length - 8} weitere';
    }

    final ok = await showDialog<bool>(
      context: context,
      builder: (dialog) => AlertDialog(
        title: const Text('Kunden aus ITFlow übernehmen?'),
        content: SingleChildScrollView(
          child: Text(
            [
              if (plan.create.isNotEmpty)
                'Neu anlegen (${plan.create.length}): '
                    '${names(plan.create.map((c) => c.name))}',
              if (plan.link.isNotEmpty)
                'Mit ITFlow verknüpfen (${plan.link.length}): '
                    '${names(plan.link.map((l) => l.$1.name))}',
            ].join('\n\n'),
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dialog, false),
            child: const Text('Abbrechen'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dialog, true),
            child: const Text('Übernehmen'),
          ),
        ],
      ),
    );
    if (ok != true) return;
    await applyClientImport(ref.read(databaseProvider), plan);
    if (!context.mounted) return;
    _snack(
      context,
      '${plan.create.length} angelegt, ${plan.link.length} verknüpft.',
    );
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final scheme = Theme.of(context).colorScheme;
    final status = ref.watch(itflowStatusProvider);
    final s = status.value;
    final configured = s != null && s.configured;
    final open = configured
        ? ref.watch(openBookingsProvider).value?.length
        : null;

    final List<Widget> lines;
    if (status.hasError) {
      lines = [Text(apiErrorText(status.error!))];
    } else if (s == null) {
      lines = const [Text('Wird geladen …')];
    } else if (!s.configured) {
      lines = const [Text('Auf dem Server nicht eingerichtet.')];
    } else {
      final last = s.lastSuccess;
      lines = [
        Text('${s.clients} Kunden · ${s.tickets} Tickets'),
        Text(
          last == null
              ? 'Noch kein erfolgreicher Abgleich'
              : 'Stand ${formatDate(last)}, ${formatTime(last)} Uhr',
        ),
        if (s.syncing) const Text('Abgleich läuft …'),
        if (s.problem.isNotEmpty)
          Text(
            itflowProblemText(s.problem),
            style: TextStyle(color: scheme.error),
          ),
      ];
    }

    return Column(
      children: [
        ListTile(
          contentPadding: EdgeInsets.zero,
          leading: const Icon(Icons.sync_alt),
          title: const Text('ITFlow'),
          subtitle: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            mainAxisSize: MainAxisSize.min,
            children: lines,
          ),
          trailing: IconButton(
            tooltip: 'Jetzt abgleichen',
            icon: const Icon(Icons.refresh),
            onPressed: configured ? () => _sync(context, ref) : null,
          ),
        ),
        if (configured) ...[
          ListTile(
            contentPadding: EdgeInsets.zero,
            leading: const Icon(Icons.confirmation_number_outlined),
            title: const Text('ITFlow-Tickets'),
            subtitle: const Text('Offene Tickets ansehen, Zeit buchen'),
            trailing: const Icon(Icons.chevron_right),
            onTap: () => context.push(itflowTicketsRoute),
          ),
          ListTile(
            contentPadding: EdgeInsets.zero,
            leading: const Icon(Icons.more_time),
            title: const Text('Zeit an ITFlow buchen'),
            subtitle: Text(switch (open) {
              null => 'Erfasste Zeit je Ticket und Tag',
              0 => 'Nichts offen',
              1 => '1 Buchung offen',
              final n => '$n Buchungen offen',
            }),
            trailing: const Icon(Icons.chevron_right),
            onTap: () => context.push(itflowBookingsRoute),
          ),
          ListTile(
            contentPadding: EdgeInsets.zero,
            leading: const Icon(Icons.group_add_outlined),
            title: const Text('Kunden aus ITFlow übernehmen'),
            subtitle: const Text('Fehlende anlegen, gleichnamige verknüpfen'),
            onTap: () => _importClients(context, ref),
          ),
        ],
      ],
    );
  }
}
