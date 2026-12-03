import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:go_router/go_router.dart';

import '../../core/api/api_client.dart';
import '../../core/settings/time_settings.dart';
import '../../core/ui/empty_state.dart';
import '../../core/ui/formatting.dart';
import '../connections/connection_state.dart';
import '../time/engine/time_math.dart';
import '../time/gap_fill_sheet.dart' show formatTime;
import 'itflow_api.dart';
import 'itflow_bookings.dart';
import 'itflow_links.dart' show ticketLabel;

const itflowBookingsRoute = '/itflow/bookings';

String _aeText(int minutes, int aeMinutes) {
  final ae = minutes / aeMinutes;
  return ae == ae.roundToDouble() ? '${ae.toInt()}' : ae.toStringAsFixed(1);
}

/// Says how much time waits for ITFlow; leads to the bookings. Shows
/// nothing when signed out or when nothing is open.
class OpenBookingsTile extends ConsumerWidget {
  const OpenBookingsTile({super.key});

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final signedIn = ref.watch(connectionProvider).value?.signedIn ?? false;
    if (!signedIn) return const SizedBox.shrink();
    final open = ref.watch(openBookingsProvider).value?.length ?? 0;
    if (open == 0) return const SizedBox.shrink();
    return ListTile(
      leading: const Icon(Icons.more_time),
      title: Text(
        open == 1
            ? '1 Buchung für ITFlow offen'
            : '$open Buchungen für ITFlow offen',
      ),
      trailing: const Icon(Icons.chevron_right),
      onTap: () => context.push(itflowBookingsRoute),
    );
  }
}

/// Recorded time with an ITFlow ticket that is not booked yet, per ticket
/// and day; each group is booked on its own.
class ItflowBookingsScreen extends ConsumerWidget {
  const ItflowBookingsScreen({super.key});

  Future<void> _book(
    BuildContext context,
    WidgetRef ref,
    BookingGroup group,
    String label,
  ) async {
    final message = await showModalBottomSheet<String>(
      context: context,
      isScrollControlled: true,
      showDragHandle: true,
      builder: (_) => _BookingSheet(group: group, label: label),
    );
    if (!context.mounted) return;
    // Also after a failure: an attempt may have been noted or dropped.
    ref.invalidate(openBookingsProvider);
    if (message == null) return;
    ScaffoldMessenger.of(context)
      ..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(content: Text(message)));
  }

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    final signedIn = ref.watch(connectionProvider).value?.signedIn ?? false;
    final groups = ref.watch(openBookingsProvider);
    final aeMinutes = ref.watch(currentTimeSettingsProvider).aeMinutes;
    final tickets = signedIn
        ? ref.watch(itflowTicketsProvider(null)).value
        : null;
    final byId = {for (final t in tickets ?? const <ItflowTicket>[]) t.id: t};

    final Widget body;
    if (!signedIn) {
      body = const EmptyState(
        icon: Icons.cloud_off_outlined,
        message:
            'Zum Buchen in den Einstellungen unter „Verbindungen“ am '
            'Quest-Log-Server anmelden.',
      );
    } else if (groups.hasError) {
      body = const EmptyState(
        icon: Icons.error_outline,
        message: 'Die erfassten Zeiten ließen sich nicht lesen.',
      );
    } else if (groups.value == null) {
      body = const Center(child: CircularProgressIndicator());
    } else if (groups.value!.isEmpty) {
      body = const EmptyState(
        icon: Icons.task_alt,
        message: 'Keine offene Zeit mit ITFlow-Ticket.',
      );
    } else {
      final list = groups.value!;
      body = ListView.separated(
        padding: const EdgeInsets.all(16),
        itemCount: list.length + 1,
        separatorBuilder: (_, _) => const SizedBox(height: 12),
        itemBuilder: (context, i) {
          if (i == 0) {
            return Text(
              'Abrechenbare Zeit von Aufgaben mit ITFlow-Ticket. Je Ticket '
              'und Tag auf volle AE aufgerundet; Pauschalen nach Abschluss '
              'der Aufgabe.',
              style: Theme.of(context).textTheme.bodySmall,
            );
          }
          final g = list[i - 1];
          final ticket = byId[g.ticketId];
          final label = ticket == null
              ? 'Ticket ${g.ticketId}'
              : ticketLabel(ticket);
          return _GroupCard(
            group: g,
            label: label,
            aeMinutes: aeMinutes,
            onBook: () => _book(context, ref, g, label),
          );
        },
      );
    }
    return Scaffold(
      appBar: AppBar(title: const Text('Zeit an ITFlow buchen')),
      body: body,
    );
  }
}

class _GroupCard extends StatelessWidget {
  const _GroupCard({
    required this.group,
    required this.label,
    required this.aeMinutes,
    required this.onBook,
  });

  static const _shownEntries = 4;

  final BookingGroup group;
  final String label;
  final int aeMinutes;
  final VoidCallback onBook;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final g = group;
    final customer = g.entries
        .map((v) => v.customer?.name)
        .nonNulls
        .firstOrNull;
    final amount = '${_aeText(g.minutes, aeMinutes)} AE = ${g.minutes} min';
    final String summary;
    if (g.pending != null) {
      summary = 'Gesendet: $amount';
    } else if (g.flatRateAe != null) {
      summary = 'Pauschale $amount · erfasst ${formatHm(g.recorded)} h';
    } else {
      summary = 'Erfasst ${formatHm(g.recorded)} h → $amount';
    }
    return Card(
      margin: EdgeInsets.zero,
      child: Padding(
        padding: const EdgeInsets.all(12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(label, style: theme.textTheme.titleMedium),
            Text(
              [formatDate(g.day), ?customer].join(' · '),
              style: theme.textTheme.bodySmall,
            ),
            const SizedBox(height: 4),
            Text(summary),
            for (final v in g.entries.take(_shownEntries))
              Text(
                '${formatTime(v.entry.start)}–${formatTime(v.entry.end!)} '
                '${v.title}',
                style: theme.textTheme.bodySmall,
                overflow: TextOverflow.ellipsis,
              ),
            if (g.entries.length > _shownEntries)
              Text(
                '+ ${g.entries.length - _shownEntries} weitere',
                style: theme.textTheme.bodySmall,
              ),
            if (g.pending != null) ...[
              const SizedBox(height: 8),
              Row(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Icon(Icons.warning_amber, color: theme.colorScheme.error),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      'Der letzte Versuch bekam keine klare Antwort. Erneut '
                      'senden bucht nicht doppelt.',
                      style: TextStyle(color: theme.colorScheme.error),
                    ),
                  ),
                ],
              ),
            ],
            Align(
              alignment: Alignment.centerRight,
              child: FilledButton.tonal(
                onPressed: onBook,
                child: Text(g.pending == null ? 'Buchen' : 'Erneut senden'),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// Confirms one group. Pops with a message for the snack bar.
class _BookingSheet extends ConsumerStatefulWidget {
  const _BookingSheet({required this.group, required this.label});

  final BookingGroup group;
  final String label;

  @override
  ConsumerState<_BookingSheet> createState() => _BookingSheetState();
}

class _BookingSheetState extends ConsumerState<_BookingSheet> {
  late final int _ae = ref.read(currentTimeSettingsProvider).aeMinutes;
  late int _minutes = widget.group.minutes;
  late final _note = TextEditingController(text: widget.group.suggestedNote);

  /// The attempt in progress. Once noted, its ID and minutes stay fixed so
  /// that repeating it never books twice.
  late PendingBooking? _attempt = widget.group.pending;
  String? _error;
  bool _busy = false;

  /// The server cannot tell whether an earlier attempt arrived.
  bool _unclear = false;

  @override
  void dispose() {
    _note.dispose();
    super.dispose();
  }

  void _step(int delta) {
    final next = delta > 0
        ? (_minutes ~/ _ae + 1) * _ae
        : ((_minutes - 1) ~/ _ae) * _ae;
    if (next < _ae || next > maxBookingMinutes) return;
    setState(() => _minutes = next);
  }

  Future<void> _submit() async {
    if (_busy) return;
    final note = _note.text.trim();
    if (note.isEmpty) {
      setState(() => _error = 'Bitte kurz beschreiben, was gemacht wurde.');
      return;
    }
    if (_minutes > maxBookingMinutes) {
      setState(
        () => _error =
            'Mehr als 24 Stunden an einem Tag. Bitte die Zeiteinträge prüfen.',
      );
      return;
    }
    setState(() {
      _busy = true;
      _error = null;
      _unclear = false;
    });
    final bookings = ref.read(itflowBookingsProvider);
    try {
      final attempt = _attempt ??= await bookings.prepare(
        widget.group,
        minutes: _minutes,
        note: note,
      );
      final receipt = await bookings.send(
        ref.read(itflowApiProvider),
        attempt,
        note: note,
      );
      if (!mounted) return;
      Navigator.pop(
        context,
        receipt.replayed
            ? 'Diese Zeit war schon in ITFlow und gilt jetzt als gebucht.'
            : '${attempt.minutes} min auf ${widget.label} gebucht.',
      );
    } catch (e) {
      if (!mounted) return;
      final code = e is ApiException ? e.code : '';
      setState(() {
        if (ItflowBookings.isRefusal(code)) _attempt = null;
        _busy = false;
        _unclear = code == 'booking_pending';
        _error = apiErrorText(e);
      });
    }
  }

  Future<void> _arrived() async {
    final attempt = _attempt;
    if (attempt == null) return;
    await ref.read(itflowBookingsProvider).markBooked(attempt);
    if (mounted) Navigator.pop(context, 'Als gebucht markiert.');
  }

  Future<void> _missing() async {
    final attempt = _attempt;
    if (attempt == null) return;
    await ref.read(itflowBookingsProvider).forget(attempt);
    if (!mounted) return;
    setState(() {
      _attempt = null;
      _unclear = false;
      _error = null;
    });
  }

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final locked = _attempt != null;
    final minutes = _attempt?.minutes ?? _minutes;
    final g = widget.group;
    return Padding(
      padding: EdgeInsets.only(bottom: MediaQuery.viewInsetsOf(context).bottom),
      child: ListView(
        shrinkWrap: true,
        padding: const EdgeInsets.fromLTRB(16, 0, 16, 24),
        children: [
          Text('Zeit buchen', style: theme.textTheme.titleLarge),
          const SizedBox(height: 4),
          Text(widget.label),
          Text(
            g.flatRateAe != null
                ? '${formatDate(g.day)} · Pauschale, erfasst '
                      '${formatHm(g.recorded)} h'
                : '${formatDate(g.day)} · erfasst ${formatHm(g.recorded)} h',
            style: theme.textTheme.bodySmall,
          ),
          const SizedBox(height: 16),
          Row(
            children: [
              IconButton.outlined(
                tooltip: 'Eine AE weniger',
                icon: const Icon(Icons.remove),
                onPressed: _busy || locked ? null : () => _step(-1),
              ),
              Expanded(
                child: Text(
                  '${_aeText(minutes, _ae)} AE = $minutes min',
                  textAlign: TextAlign.center,
                  style: theme.textTheme.titleMedium,
                ),
              ),
              IconButton.outlined(
                tooltip: 'Eine AE mehr',
                icon: const Icon(Icons.add),
                onPressed: _busy || locked ? null : () => _step(1),
              ),
            ],
          ),
          if (locked)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(
                'Die Menge bleibt wie beim ersten Versuch, damit nichts '
                'doppelt gebucht wird.',
                style: theme.textTheme.bodySmall,
              ),
            ),
          const SizedBox(height: 12),
          TextField(
            controller: _note,
            enabled: !_busy,
            minLines: 2,
            maxLines: 6,
            maxLength: maxNoteLength,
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
          if (_unclear)
            Wrap(
              spacing: 8,
              runSpacing: 8,
              alignment: WrapAlignment.end,
              children: [
                OutlinedButton(
                  onPressed: _missing,
                  child: const Text('Fehlt in ITFlow'),
                ),
                FilledButton(
                  onPressed: _arrived,
                  child: const Text('Ist in ITFlow'),
                ),
              ],
            )
          else
            FilledButton.icon(
              icon: _busy
                  ? const SizedBox.square(
                      dimension: 18,
                      child: CircularProgressIndicator(strokeWidth: 2),
                    )
                  : const Icon(Icons.more_time),
              label: Text(locked ? 'Erneut senden' : 'Buchen'),
              onPressed: _busy ? null : _submit,
            ),
        ],
      ),
    );
  }
}
