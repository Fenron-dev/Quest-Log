import 'package:drift/drift.dart' show Value;
import 'package:flutter_test/flutter_test.dart';
import 'package:quest_log/core/api/api_client.dart';
import 'package:quest_log/core/database/app_database.dart';
import 'package:quest_log/features/itflow/itflow_api.dart';
import 'package:quest_log/features/itflow/itflow_bookings.dart';
import 'package:quest_log/features/time/data/time_repository.dart';

import '../../helpers/fake_server.dart';
import '../../helpers/test_database.dart';

final _day1 = DateTime(2026, 12, 1);
final _day2 = DateTime(2026, 12, 2);

DateTime _at(DateTime day, int hour, int minute) =>
    DateTime(day.year, day.month, day.day, hour, minute);

void main() {
  late AppDatabase db;
  late TimeRepository time;
  late ItflowBookings bookings;
  late FakeServer server;
  late ItflowApi api;
  late String customerId;

  setUp(() async {
    db = createTestDatabase();
    final now = DateTime(2026, 12, 3, 18);
    time = TimeRepository(db, clock: () => now);
    bookings = ItflowBookings(db, time, clock: () => now);
    server = FakeServer();
    final client = ApiClient(store: MemorySecretStore(), transport: server);
    await client.signIn(
      Uri.parse('https://questlog.example.com'),
      'techniker',
      'richtig',
    );
    api = ItflowApi(client);
    customerId =
        (await db
                .into(db.customers)
                .insertReturning(
                  CustomersCompanion.insert(
                    name: 'Beispiel GmbH',
                    itflowClientId: const Value(1),
                  ),
                ))
            .id;
  });

  tearDown(() => db.close());

  Future<String> task(
    String title, {
    int? ticket,
    String? templateId,
    TaskStatus status = TaskStatus.inProgress,
  }) async =>
      (await db
              .into(db.tasks)
              .insertReturning(
                TasksCompanion.insert(
                  title: title,
                  customerId: Value(customerId),
                  itflowTicketId: Value(ticket),
                  templateId: Value(templateId),
                  status: Value(status),
                ),
              ))
          .id;

  Future<String> entry(
    String taskId,
    DateTime start,
    DateTime end, {
    bool? billable,
    String? note,
  }) => time.addEntry(
    start: start,
    end: end,
    taskId: taskId,
    billable: billable,
    note: note,
  );

  Future<TimeEntry> stored(String id) =>
      (db.select(db.timeEntries)..where((e) => e.id.equals(id))).getSingle();

  test('groups time per ticket and day and rounds up to whole AE', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final vpn = await task('VPN einrichten', ticket: 11);
    final internal = await task('Ablage');
    await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 23));
    await entry(printer, _at(_day1, 11, 0), _at(_day1, 11, 5));
    await entry(printer, _at(_day2, 10, 0), _at(_day2, 10, 41));
    await entry(vpn, _at(_day1, 14, 0), _at(_day1, 14, 10));
    // Not booked: no ticket, not billable.
    await entry(internal, _at(_day1, 15, 0), _at(_day1, 16, 0));
    await entry(printer, _at(_day1, 16, 0), _at(_day1, 17, 0), billable: false);

    final groups = await bookings.open();
    expect(
      [for (final g in groups) (g.day, g.ticketId, g.minutes)],
      [(_day2, 10, 50), (_day1, 10, 30), (_day1, 11, 10)],
    );
    expect(groups[1].recorded, const Duration(minutes: 28));
    expect(groups[1].entries, hasLength(2));
    expect(groups[1].suggestedNote, 'Drucker tauschen');
  });

  test('parallel time is shared before rounding', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final call = await task('Rückruf');
    await entry(printer, _at(_day1, 9, 0), _at(_day1, 10, 0));
    await entry(call, _at(_day1, 9, 0), _at(_day1, 10, 0));

    final group = (await bookings.open()).single;
    expect(group.recorded, const Duration(minutes: 30));
    expect(group.minutes, 30);
  });

  test('the AE length comes from the settings', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 16));
    expect((await bookings.open(aeMinutes: 15)).single.minutes, 30);
  });

  test("an entry's own ticket wins over its task's", () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final id = await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 10));
    await (db.update(db.timeEntries)..where((e) => e.id.equals(id))).write(
      const TimeEntriesCompanion(ticketId: Value(11)),
    );
    expect((await bookings.open()).single.ticketId, 11);
  });

  test('a flat rate is booked once, after the task is done', () async {
    final template = await db
        .into(db.templates)
        .insertReturning(
          TemplatesCompanion.insert(
            name: 'Arbeitsplatz einrichten',
            titlePattern: 'Arbeitsplatz einrichten',
            flatRateAe: const Value(3),
          ),
        );
    final setup = await task(
      'Arbeitsplatz einrichten',
      ticket: 10,
      templateId: template.id,
    );
    await entry(setup, _at(_day1, 9, 0), _at(_day1, 9, 30));
    await entry(setup, _at(_day2, 9, 0), _at(_day2, 9, 50));
    expect(await bookings.open(), isEmpty);

    await (db.update(db.tasks)..where((t) => t.id.equals(setup))).write(
      const TasksCompanion(status: Value(TaskStatus.done)),
    );
    final group = (await bookings.open()).single;
    expect(group.flatRateAe, 3);
    expect(group.minutes, 30);
    expect(group.recorded, const Duration(minutes: 80));
    expect(group.day, _day2);
  });

  test('booking marks the entries and takes them off the list', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final id = await entry(
      printer,
      _at(_day1, 9, 0),
      _at(_day1, 9, 23),
      note: 'Toner getauscht',
    );
    final group = (await bookings.open()).single;
    expect(group.suggestedNote, 'Drucker tauschen\nToner getauscht');

    final attempt = await bookings.prepare(
      group,
      minutes: group.minutes,
      note: 'Drucker getauscht',
    );
    final receipt = await bookings.send(api, attempt, note: attempt.note);
    expect(receipt.replayed, isFalse);
    expect(server.bookings.single, {
      'ticket_id': 10,
      'booking_id': attempt.id,
      'minutes': 30,
      'note': 'Drucker getauscht',
    });
    final e = await stored(id);
    expect(e.syncedToItflow, isTrue);
    expect(e.ticketId, 10);
    expect(await bookings.pending(), isEmpty);
    expect(await bookings.open(), isEmpty);
  });

  test('a lost answer is repeated with the same ID and books once', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final id = await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 23));
    final group = (await bookings.open()).single;
    final attempt = await bookings.prepare(
      group,
      minutes: group.minutes,
      note: 'Test',
    );

    server.loseNextAnswer = true;
    await expectLater(
      bookings.send(api, attempt),
      throwsA(
        isA<ApiException>().having((e) => e.code, 'code', ApiException.network),
      ),
    );
    expect((await stored(id)).syncedToItflow, isFalse);

    // The list now offers to repeat exactly this attempt.
    final again = (await bookings.open()).single;
    expect(again.pending?.id, attempt.id);
    expect(again.minutes, 30);

    final receipt = await bookings.send(api, again.pending!);
    expect(receipt.replayed, isTrue);
    expect(server.booked, hasLength(1));
    expect(server.bookings.map((b) => b['booking_id']).toSet(), {attempt.id});
    expect((await stored(id)).syncedToItflow, isTrue);
    expect(await bookings.open(), isEmpty);
  });

  test('a refusal drops the attempt so the next one starts fresh', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 23));
    final group = (await bookings.open()).single;
    final attempt = await bookings.prepare(group, minutes: 30, note: 'Test');

    server.bookingError = 'ticket_closed';
    await expectLater(
      bookings.send(api, attempt),
      throwsA(isA<ApiException>()),
    );
    expect(await bookings.pending(), isEmpty);
    expect((await bookings.open()).single.pending, isNull);
  });

  test('an unclear earlier attempt is settled by hand', () async {
    final printer = await task('Drucker tauschen', ticket: 10);
    final first = await entry(printer, _at(_day1, 9, 0), _at(_day1, 9, 23));
    await entry(printer, _at(_day2, 9, 0), _at(_day2, 9, 5));
    final groups = await bookings.open();
    final a = await bookings.prepare(groups[0], minutes: 10, note: 'A');
    final b = await bookings.prepare(groups[1], minutes: 30, note: 'B');

    server.bookingError = 'booking_pending';
    for (final attempt in [a, b]) {
      await expectLater(
        bookings.send(api, attempt),
        throwsA(
          isA<ApiException>().having((e) => e.code, 'code', 'booking_pending'),
        ),
      );
    }
    expect(await bookings.pending(), hasLength(2));

    // Found in ITFlow: counts as booked.
    await bookings.markBooked(b);
    expect((await stored(first)).syncedToItflow, isTrue);
    // Missing in ITFlow: the time is offered again under a new ID.
    await bookings.forget(a);
    final open = (await bookings.open()).single;
    expect(open.pending, isNull);
    expect(open.day, _day2);
    expect(await bookings.pending(), isEmpty);
  });

  test('pending attempts survive a broken note', () async {
    await db.writeSetting('itflow_pending_bookings', 'kein JSON');
    expect(await bookings.pending(), isEmpty);
    expect(PendingBooking.fromJson({'id': 1}), isNull);
  });
}
