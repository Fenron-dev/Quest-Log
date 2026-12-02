import 'package:material_ui/material_ui.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/settings/time_settings.dart';
import '../../core/ui/empty_state.dart';
import '../connections/connection_state.dart';
import 'itflow_api.dart';

const itflowTicketsRoute = '/itflow/tickets';

/// Open ITFlow tickets from the server's copy; tapping one books time.
class ItflowTicketsScreen extends ConsumerStatefulWidget {
  const ItflowTicketsScreen({super.key});

  @override
  ConsumerState<ItflowTicketsScreen> createState() =>
      _ItflowTicketsScreenState();
}

class _ItflowTicketsScreenState extends ConsumerState<ItflowTicketsScreen> {
  int? _clientId;
  String _query = '';

  void _reload() {
    ref
      ..invalidate(itflowClientsProvider)
      ..invalidate(itflowTicketsProvider(_clientId));
  }

  Future<void> _book(ItflowTicket ticket, String? clientName) async {
    final receipt = await showModalBottomSheet<(BookingReceipt, int)>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      builder: (_) => _BookTimeSheet(ticket: ticket, clientName: clientName),
    );
    if (receipt == null || !mounted) return;
    final (result, minutes) = receipt;
    ScaffoldMessenger.of(context)
      ..hideCurrentSnackBar()
      ..showSnackBar(
        SnackBar(
          content: Text(
            result.replayed
                ? 'Diese Buchung war schon in ITFlow.'
                : '$minutes min auf ${ticket.number} gebucht.',
          ),
        ),
      );
  }

  @override
  Widget build(BuildContext context) {
    final clients = ref.watch(itflowClientsProvider).value ?? const [];
    final names = {for (final c in clients) c.id: c.name};
    final tickets = ref.watch(itflowTicketsProvider(_clientId));
    final query = _query.trim().toLowerCase();

    final Widget body;
    if (tickets.hasError) {
      body = EmptyState(
        icon: Icons.cloud_off_outlined,
        message: apiErrorText(tickets.error!),
        action: OutlinedButton(
          onPressed: _reload,
          child: const Text('Erneut versuchen'),
        ),
      );
    } else if (tickets.value == null) {
      body = const Center(child: CircularProgressIndicator());
    } else {
      final shown = [
        for (final t in tickets.value!)
          if (query.isEmpty ||
              t.number.toLowerCase().contains(query) ||
              t.subject.toLowerCase().contains(query) ||
              (names[t.clientId] ?? '').toLowerCase().contains(query))
            t,
      ];
      body = shown.isEmpty
          ? const EmptyState(
              icon: Icons.inbox_outlined,
              message: 'Keine offenen Tickets gefunden.',
            )
          : ListView.separated(
              itemCount: shown.length,
              separatorBuilder: (_, _) => const Divider(height: 1),
              itemBuilder: (context, i) {
                final t = shown[i];
                final client = names[t.clientId];
                return ListTile(
                  title: Text('${t.number} · ${t.subject}'),
                  subtitle: Text(
                    [
                      client ?? 'Ohne Kunde',
                      if (t.statusName.isNotEmpty) t.statusName,
                      if (t.priority.isNotEmpty) t.priority,
                    ].join(' · '),
                  ),
                  trailing: const Icon(Icons.more_time),
                  onTap: () => _book(t, client),
                );
              },
            );
    }

    return Scaffold(
      appBar: AppBar(
        title: const Text('ITFlow-Tickets'),
        actions: [
          IconButton(
            tooltip: 'Neu laden',
            icon: const Icon(Icons.refresh),
            onPressed: _reload,
          ),
        ],
      ),
      body: Column(
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 8, 16, 0),
            child: DropdownButtonFormField<int?>(
              initialValue: _clientId,
              isExpanded: true,
              decoration: const InputDecoration(
                labelText: 'Kunde',
                border: OutlineInputBorder(),
                isDense: true,
              ),
              items: [
                const DropdownMenuItem<int?>(
                  value: null,
                  child: Text('Alle Kunden'),
                ),
                for (final c in clients)
                  if (!c.archived)
                    DropdownMenuItem<int?>(
                      value: c.id,
                      child: Text(c.name, overflow: TextOverflow.ellipsis),
                    ),
              ],
              onChanged: (v) => setState(() => _clientId = v),
            ),
          ),
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 12, 16, 8),
            child: TextField(
              decoration: const InputDecoration(
                labelText: 'Suchen',
                hintText: 'Nummer, Betreff oder Kunde',
                prefixIcon: Icon(Icons.search),
                border: OutlineInputBorder(),
                isDense: true,
              ),
              onChanged: (v) => setState(() => _query = v),
            ),
          ),
          Expanded(child: body),
        ],
      ),
    );
  }
}

/// Books time on one ticket. Pops with the receipt and the booked minutes.
class _BookTimeSheet extends ConsumerStatefulWidget {
  const _BookTimeSheet({required this.ticket, required this.clientName});

  final ItflowTicket ticket;
  final String? clientName;

  @override
  ConsumerState<_BookTimeSheet> createState() => _BookTimeSheetState();
}

class _BookTimeSheetState extends ConsumerState<_BookTimeSheet> {
  static const _maxMinutes = 24 * 60;

  late final int _ae = ref.read(currentTimeSettingsProvider).aeMinutes;
  late final _minutes = TextEditingController(text: '$_ae');
  final _note = TextEditingController();
  // Kept across retries so a repeated attempt never books twice; a new
  // amount gets a new ID.
  String _bookingId = newBookingId();
  String? _error;
  bool _busy = false;

  @override
  void dispose() {
    _minutes.dispose();
    _note.dispose();
    super.dispose();
  }

  int? get _value {
    final v = int.tryParse(_minutes.text.trim());
    return v == null || v < 1 || v > _maxMinutes ? null : v;
  }

  void _step(int delta) {
    final current = _value ?? 0;
    // Steps land on whole AE.
    final next = delta > 0
        ? (current ~/ _ae + 1) * _ae
        : ((current - 1) ~/ _ae) * _ae;
    if (next < 1 || next > _maxMinutes) return;
    _minutes.text = '$next';
    _amountChanged();
  }

  void _amountChanged() {
    setState(() {
      _bookingId = newBookingId();
      _error = null;
    });
  }

  Future<void> _submit() async {
    if (_busy) return;
    final minutes = _value;
    final note = _note.text.trim();
    if (minutes == null) {
      setState(() => _error = 'Bitte 1 bis $_maxMinutes Minuten eingeben.');
      return;
    }
    if (note.isEmpty) {
      setState(() => _error = 'Bitte kurz beschreiben, was gemacht wurde.');
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
    });
    try {
      final receipt = await ref
          .read(itflowApiProvider)
          .bookTime(
            bookingId: _bookingId,
            ticketId: widget.ticket.id,
            minutes: minutes,
            note: note,
          );
      if (mounted) Navigator.pop(context, (receipt, minutes));
    } catch (e) {
      if (!mounted) return;
      setState(() {
        _busy = false;
        _error = apiErrorText(e);
      });
    }
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final minutes = _value;
    final ae = minutes == null ? null : minutes / _ae;
    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: ListView(
        shrinkWrap: true,
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 24),
        children: [
          Text('Zeit buchen', style: theme.textTheme.titleLarge),
          const SizedBox(height: 4),
          Text('${widget.ticket.number} · ${widget.ticket.subject}'),
          if (widget.clientName != null)
            Text(widget.clientName!, style: theme.textTheme.bodySmall),
          const SizedBox(height: 16),
          Row(
            children: [
              IconButton.outlined(
                tooltip: 'Eine AE weniger',
                icon: const Icon(Icons.remove),
                onPressed: _busy ? null : () => _step(-1),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: TextField(
                  controller: _minutes,
                  enabled: !_busy,
                  keyboardType: TextInputType.number,
                  inputFormatters: [FilteringTextInputFormatter.digitsOnly],
                  textAlign: TextAlign.center,
                  decoration: InputDecoration(
                    labelText: 'Minuten',
                    helperText: ae == null
                        ? ' '
                        : '= ${ae == ae.roundToDouble() ? ae.toInt() : ae.toStringAsFixed(1)} AE',
                    border: const OutlineInputBorder(),
                  ),
                  onChanged: (_) => _amountChanged(),
                ),
              ),
              const SizedBox(width: 8),
              IconButton.outlined(
                tooltip: 'Eine AE mehr',
                icon: const Icon(Icons.add),
                onPressed: _busy ? null : () => _step(1),
              ),
            ],
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _note,
            enabled: !_busy,
            minLines: 2,
            maxLines: 6,
            maxLength: 4000,
            textCapitalization: TextCapitalization.sentences,
            decoration: const InputDecoration(
              labelText: 'Was wurde gemacht?',
              border: OutlineInputBorder(),
            ),
          ),
          Text(
            'Wird als interne Notiz mit Arbeitszeit im Ticket gespeichert. '
            'Der Kunde bekommt keine E-Mail.',
            style: theme.textTheme.bodySmall,
          ),
          if (_error != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: Text(
                _error!,
                style: TextStyle(color: theme.colorScheme.error),
              ),
            ),
          const SizedBox(height: 16),
          FilledButton.icon(
            icon: _busy
                ? const SizedBox.square(
                    dimension: 18,
                    child: CircularProgressIndicator(strokeWidth: 2),
                  )
                : const Icon(Icons.more_time),
            label: const Text('Buchen'),
            onPressed: _busy ? null : _submit,
          ),
        ],
      ),
    );
  }
}
