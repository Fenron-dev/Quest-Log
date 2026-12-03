import 'package:drift/drift.dart' show Value;
import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/database/app_database.dart';
import '../../core/ui/color_palette.dart';
import '../connections/connection_state.dart';
import 'itflow_api.dart';

/// What taking over the ITFlow clients as local customers would do.
class ClientImportPlan {
  const ClientImportPlan({required this.create, required this.link});

  /// ITFlow clients without a local customer; they get one.
  final List<ItflowClient> create;

  /// Local customers without a link whose name matches an ITFlow client.
  final List<(Customer, ItflowClient)> link;

  bool get isEmpty => create.isEmpty && link.isEmpty;
}

String _nameKey(String name) => name.trim().toLowerCase();

/// Plans the import. Archived clients and clients that already have a
/// local customer are left out; a local customer with the same name (case
/// ignored) is linked instead of getting a twin.
ClientImportPlan planClientImport(
  List<Customer> customers,
  List<ItflowClient> clients,
) {
  final linked = {
    for (final c in customers)
      if (c.itflowClientId != null) c.itflowClientId!,
  };
  final unlinkedByName = <String, Customer>{};
  for (final c in customers) {
    if (c.itflowClientId == null) {
      unlinkedByName.putIfAbsent(_nameKey(c.name), () => c);
    }
  }
  final create = <ItflowClient>[];
  final link = <(Customer, ItflowClient)>[];
  for (final client in clients) {
    if (client.archived ||
        client.name.trim().isEmpty ||
        linked.contains(client.id)) {
      continue;
    }
    final match = unlinkedByName.remove(_nameKey(client.name));
    if (match != null) {
      link.add((match, client));
    } else {
      create.add(client);
    }
  }
  return ClientImportPlan(create: create, link: link);
}

/// Carries out [plan] in one transaction.
Future<void> applyClientImport(AppDatabase db, ClientImportPlan plan) =>
    db.transaction(() async {
      final now = DateTime.now();
      for (final (customer, client) in plan.link) {
        await (db.update(
          db.customers,
        )..where((t) => t.id.equals(customer.id))).write(
          CustomersCompanion(
            itflowClientId: Value(client.id),
            updatedAt: Value(now),
          ),
        );
      }
      const colors = ColorPalette.colors;
      for (final (i, client) in plan.create.indexed) {
        await db
            .into(db.customers)
            .insert(
              CustomersCompanion.insert(
                name: client.name.trim(),
                itflowClientId: Value(client.id),
                color: Value(colors[i % colors.length].value),
              ),
            );
      }
    });

/// Result of a picker: null when dismissed, `(id: null)` to remove the
/// link.
typedef LinkChoice = ({int? id});

/// Field in an edit form that shows the linked ITFlow client.
class ItflowClientField extends ConsumerWidget {
  const ItflowClientField({
    super.key,
    required this.value,
    required this.onChanged,
  });

  final int? value;
  final ValueChanged<int?> onChanged;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final signedIn = ref.watch(connectionProvider).value?.signedIn ?? false;
    if (!signedIn && value == null) return const SizedBox.shrink();
    final clients = signedIn && value != null
        ? ref.watch(itflowClientsProvider).value
        : null;
    final name = clients?.where((c) => c.id == value).firstOrNull?.name;
    return _LinkField(
      label: 'ITFlow-Kunde',
      text: value == null
          ? 'Nicht verknüpft'
          : name ?? 'ITFlow-Kunde Nr. $value',
      linked: value != null,
      onUnlink: () => onChanged(null),
      onTap: signedIn
          ? () async {
              final choice = await showDialog<LinkChoice>(
                context: context,
                builder: (_) => _ClientPicker(current: value),
              );
              if (choice != null) onChanged(choice.id);
            }
          : null,
    );
  }
}

/// Field in an edit form that shows the linked ITFlow ticket.
class ItflowTicketField extends ConsumerWidget {
  const ItflowTicketField({
    super.key,
    required this.value,
    required this.clientId,
    required this.onChanged,
  });

  final int? value;

  /// ITFlow client of the customer, if linked; narrows the choice.
  final int? clientId;
  final ValueChanged<int?> onChanged;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final signedIn = ref.watch(connectionProvider).value?.signedIn ?? false;
    if (!signedIn && value == null) return const SizedBox.shrink();
    final tickets = signedIn && value != null
        ? ref.watch(itflowTicketsProvider(null)).value
        : null;
    final ticket = tickets?.where((t) => t.id == value).firstOrNull;
    return _LinkField(
      label: 'ITFlow-Ticket',
      text: value == null
          ? 'Kein Ticket'
          : ticket == null
          ? 'Ticket $value'
          : ticketLabel(ticket),
      linked: value != null,
      onUnlink: () => onChanged(null),
      onTap: signedIn
          ? () async {
              final choice = await showDialog<LinkChoice>(
                context: context,
                builder: (_) =>
                    _TicketPicker(current: value, clientId: clientId),
              );
              if (choice != null) onChanged(choice.id);
            }
          : null,
    );
  }
}

String ticketLabel(ItflowTicket t) => '${t.number} · ${t.subject}';

class _LinkField extends StatelessWidget {
  const _LinkField({
    required this.label,
    required this.text,
    required this.linked,
    required this.onUnlink,
    required this.onTap,
  });

  final String label;
  final String text;
  final bool linked;
  final VoidCallback onUnlink;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    return InkWell(
      onTap: onTap,
      child: InputDecorator(
        decoration: InputDecoration(
          labelText: label,
          border: const OutlineInputBorder(),
          enabled: onTap != null || linked,
          suffixIcon: linked
              ? IconButton(
                  tooltip: 'Verknüpfung lösen',
                  icon: const Icon(Icons.link_off),
                  onPressed: onUnlink,
                )
              : const Icon(Icons.arrow_drop_down),
        ),
        child: Text(text, overflow: TextOverflow.ellipsis),
      ),
    );
  }
}

/// Search field and list in a picker dialog.
class _PickerFrame extends StatelessWidget {
  const _PickerFrame({
    required this.title,
    required this.onQuery,
    required this.body,
    this.filter,
  });

  final String title;
  final ValueChanged<String> onQuery;
  final Widget body;
  final Widget? filter;

  @override
  Widget build(BuildContext context) {
    return AlertDialog(
      title: Text(title),
      contentPadding: const EdgeInsets.fromLTRB(16, 16, 16, 0),
      content: SizedBox(
        width: 480,
        height: 420,
        child: Column(
          children: [
            TextField(
              decoration: const InputDecoration(
                labelText: 'Suchen',
                prefixIcon: Icon(Icons.search),
                border: OutlineInputBorder(),
                isDense: true,
              ),
              onChanged: onQuery,
            ),
            ?filter,
            const SizedBox(height: 8),
            Expanded(child: body),
          ],
        ),
      ),
      actions: [
        TextButton(
          onPressed: () => Navigator.pop(context),
          child: const Text('Abbrechen'),
        ),
      ],
    );
  }
}

Widget _loadingOrError(AsyncValue<Object?> value) => value.hasError
    ? Center(
        child: Text(apiErrorText(value.error!), textAlign: TextAlign.center),
      )
    : const Center(child: CircularProgressIndicator());

class _ClientPicker extends ConsumerStatefulWidget {
  const _ClientPicker({required this.current});

  final int? current;

  @override
  ConsumerState<_ClientPicker> createState() => _ClientPickerState();
}

class _ClientPickerState extends ConsumerState<_ClientPicker> {
  String _query = '';

  @override
  Widget build(BuildContext context) {
    final clients = ref.watch(itflowClientsProvider);
    final query = _query.trim().toLowerCase();
    final shown = [
      for (final c in clients.value ?? const <ItflowClient>[])
        if (!c.archived &&
            (query.isEmpty ||
                c.name.toLowerCase().contains(query) ||
                c.abbreviation.toLowerCase().contains(query)))
          c,
    ];
    return _PickerFrame(
      title: 'ITFlow-Kunde wählen',
      onQuery: (v) => setState(() => _query = v),
      body: clients.value == null
          ? _loadingOrError(clients)
          : shown.isEmpty
          ? const Center(child: Text('Keine Kunden gefunden.'))
          : ListView.builder(
              itemCount: shown.length,
              itemBuilder: (context, i) {
                final c = shown[i];
                return ListTile(
                  title: Text(c.name),
                  subtitle: c.abbreviation.isEmpty
                      ? null
                      : Text(c.abbreviation),
                  selected: c.id == widget.current,
                  onTap: () => Navigator.pop<LinkChoice>(context, (id: c.id)),
                );
              },
            ),
    );
  }
}

class _TicketPicker extends ConsumerStatefulWidget {
  const _TicketPicker({required this.current, required this.clientId});

  final int? current;
  final int? clientId;

  @override
  ConsumerState<_TicketPicker> createState() => _TicketPickerState();
}

class _TicketPickerState extends ConsumerState<_TicketPicker> {
  String _query = '';
  late bool _onlyClient = widget.clientId != null;

  @override
  Widget build(BuildContext context) {
    final tickets = ref.watch(
      itflowTicketsProvider(_onlyClient ? widget.clientId : null),
    );
    final clients = ref.watch(itflowClientsProvider).value ?? const [];
    final names = {for (final c in clients) c.id: c.name};
    final query = _query.trim().toLowerCase();
    final shown = [
      for (final t in tickets.value ?? const <ItflowTicket>[])
        if (query.isEmpty ||
            t.number.toLowerCase().contains(query) ||
            t.subject.toLowerCase().contains(query) ||
            (names[t.clientId] ?? '').toLowerCase().contains(query))
          t,
    ];
    return _PickerFrame(
      title: 'ITFlow-Ticket wählen',
      onQuery: (v) => setState(() => _query = v),
      filter: widget.clientId == null
          ? null
          : SwitchListTile(
              contentPadding: EdgeInsets.zero,
              dense: true,
              title: const Text('Nur Tickets dieses Kunden'),
              value: _onlyClient,
              onChanged: (v) => setState(() => _onlyClient = v),
            ),
      body: tickets.value == null
          ? _loadingOrError(tickets)
          : shown.isEmpty
          ? const Center(child: Text('Keine offenen Tickets gefunden.'))
          : ListView.builder(
              itemCount: shown.length,
              itemBuilder: (context, i) {
                final t = shown[i];
                return ListTile(
                  title: Text(ticketLabel(t)),
                  subtitle: Text(names[t.clientId] ?? 'Ohne Kunde'),
                  selected: t.id == widget.current,
                  onTap: () => Navigator.pop<LinkChoice>(context, (id: t.id)),
                );
              },
            ),
    );
  }
}
