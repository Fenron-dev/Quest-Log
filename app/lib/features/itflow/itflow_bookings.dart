import 'dart:convert';

import 'package:drift/drift.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/api/api_client.dart';
import '../../core/database/app_database.dart';
import '../../core/database/database_provider.dart';
import '../../core/settings/time_settings.dart';
import '../time/data/time_repository.dart';
import '../time/engine/time_math.dart';
import 'itflow_api.dart';

/// The ITFlow ticket an entry belongs to: its own or its task's.
int? ticketOf(EntryView v) => v.entry.ticketId ?? v.task?.itflowTicketId;

/// A booking that was sent without a clear answer. It is kept until the
/// outcome is known, because repeating it with the same ID never books
/// twice while a new ID could.
class PendingBooking {
  const PendingBooking({
    required this.id,
    required this.ticketId,
    required this.day,
    required this.minutes,
    required this.note,
    required this.entryIds,
  });

  final String id;
  final int ticketId;
  final DateTime day;
  final int minutes;
  final String note;
  final List<String> entryIds;

  Map<String, Object?> toJson() => {
    'id': id,
    'ticket': ticketId,
    'day': day.toIso8601String(),
    'minutes': minutes,
    'note': note,
    'entries': entryIds,
  };

  static PendingBooking? fromJson(Object? json) {
    if (json is! Map) return null;
    final id = json['id'];
    final ticket = json['ticket'];
    final day = json['day'];
    final minutes = json['minutes'];
    final note = json['note'];
    final entries = json['entries'];
    final parsedDay = day is String ? DateTime.tryParse(day) : null;
    if (id is! String ||
        ticket is! int ||
        parsedDay == null ||
        minutes is! int ||
        note is! String ||
        entries is! List) {
      return null;
    }
    return PendingBooking(
      id: id,
      ticketId: ticket,
      day: parsedDay,
      minutes: minutes,
      note: note,
      entryIds: entries.whereType<String>().toList(),
    );
  }
}

/// Unbooked time on one ticket: one day's time, or a task's flat rate.
class BookingGroup {
  const BookingGroup({
    required this.ticketId,
    required this.day,
    required this.entries,
    required this.recorded,
    required this.minutes,
    this.flatRateAe,
    this.pending,
  });

  final int ticketId;

  /// Day of the time; for a flat rate the day of the task's last entry.
  final DateTime day;

  /// The entries booked together, oldest first.
  final List<EntryView> entries;

  /// Recorded time with parallel time already shared out.
  final Duration recorded;

  /// Minutes to book: the recorded time rounded up to whole AE, or the
  /// flat rate. For a pending booking the minutes sent then.
  final int minutes;

  /// Set when the task is billed at a flat rate.
  final int? flatRateAe;

  /// An earlier attempt without a clear answer.
  final PendingBooking? pending;

  /// What was worked on, from the tasks and the entries' notes.
  String get suggestedNote {
    final pending = this.pending;
    if (pending != null) return pending.note;
    final lines = <String>{
      for (final v in entries)
        ?(v.task?.title ?? QuickStartKind.labelFor(v.entry.category)),
      for (final v in entries) ?v.entry.note,
    }.map((l) => l.trim()).where((l) => l.isNotEmpty).toSet();
    final text = lines.join('\n');
    return text.length > maxNoteLength
        ? text.substring(0, maxNoteLength)
        : text;
  }
}

/// Longest note the server takes.
const maxNoteLength = 4000;

/// Longest booking the server takes, in minutes.
const maxBookingMinutes = 24 * 60;

class _Bucket {
  _Bucket(this.ticketId, this.flatRateAe);

  final int ticketId;
  final int? flatRateAe;
  final entries = <EntryView>[];
}

/// Hands recorded time over to ITFlow: groups it per ticket and day, rounds
/// it up to whole AE, books it through the Quest-Log server and marks the
/// entries as booked.
class ItflowBookings {
  ItflowBookings(this._db, this._time, {DateTime Function()? clock})
    : _now = clock ?? DateTime.now;

  final AppDatabase _db;
  final TimeRepository _time;
  final DateTime Function() _now;

  static const _pendingKey = 'itflow_pending_bookings';

  /// Answers after which ITFlow certainly holds nothing of an attempt, so
  /// the next one may use a new ID.
  static bool isRefusal(String code) => const {
    'bad_request',
    'rate_limited',
    'itflow_not_configured',
    'ticket_unknown',
    'ticket_closed',
    'booking_conflict',
    'itflow_rejected',
    'itflow_unauthorized',
    'itflow_forbidden',
    'itflow_outdated',
  }.contains(code);

  /// Attempts without a clear answer.
  Future<List<PendingBooking>> pending() async {
    final raw = await _db.readSetting(_pendingKey);
    if (raw == null || raw.isEmpty) return [];
    try {
      final list = jsonDecode(raw);
      if (list is! List) return [];
      return [for (final j in list) ?PendingBooking.fromJson(j)];
    } on FormatException {
      return [];
    }
  }

  Future<void> _savePending(List<PendingBooking> list) => _db.writeSetting(
    _pendingKey,
    jsonEncode([for (final p in list) p.toJson()]),
  );

  /// Unbooked billable time with an ITFlow ticket: one group per ticket and
  /// day, rounded up to whole AE. A task with a flat rate forms one group
  /// once it is done. Attempts without a clear answer come first.
  Future<List<BookingGroup>> open({
    int aeMinutes = 10,
    double backgroundWeight = 0.5,
  }) async {
    final candidates = await _time.unbookedTicketEntries();
    final pendings = await pending();
    if (candidates.isEmpty && pendings.isEmpty) return const [];

    // Parallel time is shared with every entry running alongside, also
    // with those that have no ticket.
    final allocation = <String, Duration>{};
    if (candidates.isNotEmpty) {
      final now = _now();
      var from = candidates.first.entry.start;
      var to = candidates.first.entry.end!;
      for (final v in candidates) {
        if (v.entry.start.isBefore(from)) from = v.entry.start;
        if (v.entry.end!.isAfter(to)) to = v.entry.end!;
      }
      final all = await _time.entriesBetween(from, to);
      allocation.addAll(
        allocate([
          for (final v in all) v.toSpan(now),
        ], backgroundWeight: backgroundWeight),
      );
    }
    Duration recorded(List<EntryView> entries) => entries.fold(
      Duration.zero,
      (sum, v) => sum + (allocation[v.entry.id] ?? Duration.zero),
    );

    final groups = <BookingGroup>[];
    final inPending = <String>{};
    for (final p in pendings) {
      inPending.addAll(p.entryIds);
      final entries = [
        for (final v in candidates)
          if (p.entryIds.contains(v.entry.id)) v,
      ];
      groups.add(
        BookingGroup(
          ticketId: p.ticketId,
          day: p.day,
          entries: entries,
          recorded: recorded(entries),
          minutes: p.minutes,
          pending: p,
        ),
      );
    }

    final flatRates = await _flatRates(candidates);
    final buckets = <String, _Bucket>{};
    for (final v in candidates) {
      if (inPending.contains(v.entry.id)) continue;
      final ticket = ticketOf(v)!;
      final task = v.task;
      final flat = task?.templateId == null
          ? null
          : flatRates[task!.templateId!];
      final String key;
      if (flat != null) {
        // A flat rate is billed once, after the task is done.
        if (task!.status != TaskStatus.done) continue;
        key = 'flat|$ticket|${task.id}';
      } else {
        key = 'day|$ticket|${dayOf(v.entry.start).toIso8601String()}';
      }
      buckets.putIfAbsent(key, () => _Bucket(ticket, flat)).entries.add(v);
    }
    for (final b in buckets.values) {
      final time = recorded(b.entries);
      final flat = b.flatRateAe;
      final minutes = flat != null
          ? flat * aeMinutes
          : roundUpAe(time, aeMinutes: aeMinutes) * aeMinutes;
      if (minutes <= 0) continue;
      groups.add(
        BookingGroup(
          ticketId: b.ticketId,
          day: dayOf(
            (flat != null ? b.entries.last : b.entries.first).entry.start,
          ),
          entries: b.entries,
          recorded: time,
          minutes: minutes,
          flatRateAe: flat,
        ),
      );
    }

    groups.sort((a, b) {
      if ((a.pending == null) != (b.pending == null)) {
        return a.pending != null ? -1 : 1;
      }
      final byDay = b.day.compareTo(a.day);
      return byDay != 0 ? byDay : a.ticketId.compareTo(b.ticketId);
    });
    return groups;
  }

  /// Flat rate in AE per template of the candidates' tasks.
  Future<Map<String, int>> _flatRates(List<EntryView> candidates) async {
    final ids = {for (final v in candidates) ?v.task?.templateId};
    if (ids.isEmpty) return const {};
    final rows = await (_db.select(
      _db.templates,
    )..where((t) => t.id.isIn(ids) & t.flatRateAe.isNotNull())).get();
    return {for (final t in rows) t.id: t.flatRateAe!};
  }

  /// A new attempt for [group], noted before anything is sent. Repeat a
  /// [BookingGroup.pending] attempt instead of preparing a new one.
  Future<PendingBooking> prepare(
    BookingGroup group, {
    required int minutes,
    required String note,
  }) async {
    final attempt = PendingBooking(
      id: newBookingId(),
      ticketId: group.ticketId,
      day: group.day,
      minutes: minutes,
      note: note,
      entryIds: [for (final v in group.entries) v.entry.id],
    );
    await _db.transaction(
      () async => _savePending([...await pending(), attempt]),
    );
    return attempt;
  }

  /// Sends [attempt]. On success the entries count as booked; after a
  /// refusal the attempt is dropped. Any other failure keeps it, so the
  /// next try repeats it with the same ID. Throws the server's error.
  Future<BookingReceipt> send(
    ItflowApi api,
    PendingBooking attempt, {
    String? note,
  }) async {
    try {
      final receipt = await api.bookTime(
        bookingId: attempt.id,
        ticketId: attempt.ticketId,
        minutes: attempt.minutes,
        note: note ?? attempt.note,
      );
      await markBooked(attempt);
      return receipt;
    } on ApiException catch (e) {
      if (isRefusal(e.code)) await forget(attempt);
      rethrow;
    }
  }

  /// Marks the attempt's entries as booked, e.g. after checking ITFlow.
  Future<void> markBooked(PendingBooking attempt) => _db.transaction(() async {
    if (attempt.entryIds.isNotEmpty) {
      await (_db.update(
        _db.timeEntries,
      )..where((e) => e.id.isIn(attempt.entryIds))).write(
        TimeEntriesCompanion(
          syncedToItflow: const Value(true),
          ticketId: Value(attempt.ticketId),
          updatedAt: Value(_now()),
        ),
      );
    }
    await _drop(attempt);
  });

  /// Drops the attempt; its time can then be booked anew.
  Future<void> forget(PendingBooking attempt) =>
      _db.transaction(() => _drop(attempt));

  Future<void> _drop(PendingBooking attempt) async => _savePending([
    for (final p in await pending())
      if (p.id != attempt.id) p,
  ]);
}

final itflowBookingsProvider = Provider<ItflowBookings>(
  (ref) => ItflowBookings(
    ref.watch(databaseProvider),
    ref.watch(timeRepositoryProvider),
  ),
);

// A local database error would only repeat.
Duration? _noRetry(int retryCount, Object error) => null;

/// Counts changes to the data the open bookings are made of.
final _bookingInputsProvider = StreamProvider.autoDispose<int>((ref) {
  final db = ref.watch(databaseProvider);
  var changes = 0;
  return db
      .tableUpdates(
        TableUpdateQuery.onAllTables([
          db.timeEntries,
          db.tasks,
          db.templates,
          db.appSettings,
        ]),
      )
      .map((_) => ++changes);
}, retry: _noRetry);

/// Unbooked time with an ITFlow ticket, per ticket and day. Follows
/// changes to entries, tasks and noted attempts.
final openBookingsProvider = FutureProvider.autoDispose<List<BookingGroup>>((
  ref,
) {
  ref.watch(_bookingInputsProvider);
  final settings = ref.watch(currentTimeSettingsProvider);
  return ref
      .watch(itflowBookingsProvider)
      .open(
        aeMinutes: settings.aeMinutes,
        backgroundWeight: settings.backgroundWeight,
      );
}, retry: _noRetry);
