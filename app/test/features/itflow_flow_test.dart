import 'package:drift/drift.dart' show Value;
import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:go_router/go_router.dart';
import 'package:quest_log/core/api/api_client.dart';
import 'package:quest_log/core/database/app_database.dart';
import 'package:quest_log/features/time/data/time_repository.dart';

import '../helpers/fake_server.dart';
import '../helpers/test_app.dart';
import '../helpers/test_database.dart';

void main() {
  late AppDatabase db;
  late FakeServer server;
  late MemorySecretStore secrets;

  setUp(() {
    db = createTestDatabase();
    server = FakeServer();
    secrets = MemorySecretStore();
  });

  /// Signs in the way the app did on an earlier start.
  Future<void> signedIn(WidgetTester tester) async {
    await tester.runAsync(
      () => ApiClient(store: secrets, transport: server).signIn(
        Uri.parse('https://questlog.example.com'),
        'techniker',
        'richtig',
      ),
    );
  }

  Future<void> go(WidgetTester tester, String location) async {
    GoRouter.of(tester.element(find.byType(Scaffold).first)).go(location);
    await settleAsync(tester);
  }

  Finder inDialog(Finder finder) =>
      find.descendant(of: find.byType(AlertDialog), matching: finder);

  Finder inSheet(Finder finder) =>
      find.descendant(of: find.byType(BottomSheet), matching: finder);

  testWidgets('takes over the ITFlow clients as customers', (tester) async {
    await signedIn(tester);
    await tester.runAsync(
      () => db
          .into(db.customers)
          .insert(CustomersCompanion.insert(name: 'Beispiel GmbH')),
    );
    await pumpTestApp(tester, db, secrets: secrets, transport: server);
    await tester.tap(find.byTooltip('Einstellungen'));
    await settleAsync(tester);
    final take = find.text('Kunden aus ITFlow übernehmen');
    await tester.scrollUntilVisible(
      take,
      200,
      scrollable: find.descendant(
        of: find.byType(ListView).last,
        matching: find.byType(Scrollable),
      ),
    );
    await settleAsync(tester);

    await tester.tap(take);
    await settleAsync(tester);
    expect(
      inDialog(
        find.text(
          'Neu anlegen (1): Muster AG\n\n'
          'Mit ITFlow verknüpfen (1): Beispiel GmbH',
        ),
      ),
      findsOneWidget,
    );
    await tester.tap(inDialog(find.text('Übernehmen')));
    await settleAsync(tester);
    expect(find.text('1 angelegt, 1 verknüpft.'), findsOneWidget);

    final customers = await tester.runAsync(
      () => db.select(db.customers).get(),
    );
    expect(
      {for (final c in customers!) c.name: c.itflowClientId},
      {'Beispiel GmbH': 1, 'Muster AG': 2},
    );

    await closeTestApp(tester, db);
  });

  testWidgets('links a customer to an ITFlow client', (tester) async {
    await signedIn(tester);
    final customer = await tester.runAsync(
      () => db
          .into(db.customers)
          .insertReturning(CustomersCompanion.insert(name: 'Muster AG')),
    );
    await pumpTestApp(tester, db, secrets: secrets, transport: server);
    await go(tester, '/customers/${customer!.id}/edit');

    await tester.tap(find.text('Nicht verknüpft'));
    await settleAsync(tester);
    expect(inDialog(find.text('Beispiel GmbH')), findsOneWidget);
    await tester.enterText(inDialog(find.byType(TextField)), 'mus');
    await tester.pumpAndSettle();
    expect(inDialog(find.text('Beispiel GmbH')), findsNothing);
    await tester.tap(inDialog(find.text('Muster AG')));
    await settleAsync(tester);
    expect(find.byTooltip('Verknüpfung lösen'), findsOneWidget);

    await tester.tap(find.text('Speichern'));
    await settleAsync(tester);
    final saved = await tester.runAsync(
      () => (db.select(
        db.customers,
      )..where((c) => c.id.equals(customer.id))).getSingle(),
    );
    expect(saved!.itflowClientId, 2);

    await closeTestApp(tester, db);
  });

  testWidgets('links a task to a ticket and books its time', (tester) async {
    await signedIn(tester);
    final taskId = await tester.runAsync(() async {
      final c = await db
          .into(db.customers)
          .insertReturning(
            CustomersCompanion.insert(
              name: 'Beispiel GmbH',
              itflowClientId: const Value(1),
            ),
          );
      final t = await db
          .into(db.tasks)
          .insertReturning(
            TasksCompanion.insert(
              title: 'Drucker tauschen',
              customerId: Value(c.id),
            ),
          );
      await TimeRepository(db).addEntry(
        start: DateTime(2026, 12, 2, 9),
        end: DateTime(2026, 12, 2, 9, 23),
        taskId: t.id,
        note: 'Toner getauscht',
      );
      return t.id;
    });
    await pumpTestApp(tester, db, secrets: secrets, transport: server);

    // Nothing to book while the task has no ticket.
    await go(tester, '/itflow/bookings');
    expect(find.text('Keine offene Zeit mit ITFlow-Ticket.'), findsOneWidget);

    await go(tester, '/task/$taskId/edit');
    await tester.tap(find.text('Kein Ticket'));
    await settleAsync(tester);
    // Only the tickets of the customer's ITFlow client.
    expect(inDialog(find.text('TKT-10 · Drucker tauschen')), findsOneWidget);
    expect(inDialog(find.text('TKT-11 · VPN einrichten')), findsNothing);
    await tester.tap(inDialog(find.text('TKT-10 · Drucker tauschen')));
    await settleAsync(tester);
    expect(find.text('TKT-10 · Drucker tauschen'), findsOneWidget);
    await tester.tap(find.text('Speichern'));
    await settleAsync(tester);
    final task = await tester.runAsync(
      () =>
          (db.select(db.tasks)..where((t) => t.id.equals(taskId!))).getSingle(),
    );
    expect(task!.itflowTicketId, 10);

    await go(tester, '/itflow/bookings');
    expect(find.text('TKT-10 · Drucker tauschen'), findsOneWidget);
    expect(find.text('02.12.2026 · Beispiel GmbH'), findsOneWidget);
    expect(find.text('Erfasst 0:23 h → 3 AE = 30 min'), findsOneWidget);
    await tester.tap(find.text('Buchen'));
    await settleAsync(tester);

    expect(
      inSheet(find.text('Drucker tauschen\nToner getauscht')),
      findsOneWidget,
    );
    expect(inSheet(find.text('3 AE = 30 min')), findsOneWidget);
    await tester.tap(inSheet(find.text('Buchen')));
    await settleAsync(tester);

    expect(
      find.text('30 min auf TKT-10 · Drucker tauschen gebucht.'),
      findsOneWidget,
    );
    expect(find.text('Keine offene Zeit mit ITFlow-Ticket.'), findsOneWidget);
    expect(server.bookings.single['minutes'], 30);
    expect(server.bookings.single['note'], 'Drucker tauschen\nToner getauscht');
    final entries = await tester.runAsync(
      () => db.select(db.timeEntries).get(),
    );
    expect(entries!.single.syncedToItflow, isTrue);

    await closeTestApp(tester, db);
  });

  testWidgets('a lost answer is sent again without booking twice', (
    tester,
  ) async {
    await signedIn(tester);
    await tester.runAsync(() async {
      final t = await db
          .into(db.tasks)
          .insertReturning(
            TasksCompanion.insert(
              title: 'VPN einrichten',
              itflowTicketId: const Value(11),
            ),
          );
      await TimeRepository(db).addEntry(
        start: DateTime(2026, 12, 2, 14),
        end: DateTime(2026, 12, 2, 14, 10),
        taskId: t.id,
        billable: true,
      );
    });
    await pumpTestApp(tester, db, secrets: secrets, transport: server);
    await tester.tap(find.text('Mein Tag'));
    await settleAsync(tester);
    await tester.tap(find.text('1 Buchung für ITFlow offen'));
    await settleAsync(tester);
    expect(find.text('Zeit an ITFlow buchen'), findsOneWidget);

    server.loseNextAnswer = true;
    await tester.tap(find.text('Buchen'));
    await settleAsync(tester);
    await tester.tap(inSheet(find.text('Buchen')));
    await settleAsync(tester);
    expect(
      inSheet(find.textContaining('Server nicht erreichbar')),
      findsOneWidget,
    );
    // Amount and ID stay fixed for the repeat.
    expect(inSheet(find.text('Erneut senden')), findsOneWidget);
    await tester.tap(inSheet(find.text('Erneut senden')));
    await settleAsync(tester);

    expect(
      find.text('Diese Zeit war schon in ITFlow und gilt jetzt als gebucht.'),
      findsOneWidget,
    );
    expect(server.booked, hasLength(1));
    expect(server.bookings, hasLength(2));
    expect(find.text('Keine offene Zeit mit ITFlow-Ticket.'), findsOneWidget);

    // Back in Mein Tag the hint is gone.
    await tester.tap(find.byType(BackButton));
    await settleAsync(tester);
    expect(find.text('1 Buchung für ITFlow offen'), findsNothing);

    await closeTestApp(tester, db);
  });
}
