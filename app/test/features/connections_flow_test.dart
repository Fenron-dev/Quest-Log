import 'package:material_ui/material_ui.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:quest_log/core/database/app_database.dart';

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

  Future<void> openConnections(WidgetTester tester) async {
    await pumpTestApp(tester, db, secrets: secrets, transport: server);
    await tester.tap(find.byTooltip('Einstellungen'));
    await settleAsync(tester);
    await tester.scrollUntilVisible(
      find.text('Quest-Log-Server'),
      200,
      scrollable: find.descendant(
        of: find.byType(ListView).last,
        matching: find.byType(Scrollable),
      ),
    );
    await settleAsync(tester);
  }

  /// Waits until a snack bar is gone so it can't cover a tap target.
  Future<void> dismissSnack(WidgetTester tester) async {
    await tester.pump(const Duration(seconds: 5));
    await tester.pumpAndSettle();
  }

  Finder inDialog(Finder finder) =>
      find.descendant(of: find.byType(AlertDialog), matching: finder);

  /// Scrolls the settings until [finder] is on screen.
  Future<void> reveal(WidgetTester tester, Finder finder) async {
    await tester.scrollUntilVisible(
      finder,
      200,
      scrollable: find.descendant(
        of: find.byType(ListView).last,
        matching: find.byType(Scrollable),
      ),
    );
    await tester.pumpAndSettle();
  }

  Future<void> signIn(
    WidgetTester tester, {
    String password = 'richtig',
  }) async {
    await tester.tap(find.widgetWithText(FilledButton, 'Anmelden'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Server-Adresse'),
      'questlog.example.com',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Benutzername'),
      'techniker',
    );
    await tester.enterText(
      find.widgetWithText(TextField, 'Passwort'),
      password,
    );
    await tester.tap(inDialog(find.widgetWithText(FilledButton, 'Anmelden')));
    await settleAsync(tester);
    await dismissSnack(tester);
  }

  testWidgets('sign in, see ITFlow, book time on a ticket, sign out', (
    tester,
  ) async {
    await openConnections(tester);
    expect(find.text('Nicht angemeldet. Nötig für ITFlow.'), findsOneWidget);

    await signIn(tester);
    expect(find.byType(AlertDialog), findsNothing);
    expect(
      find.text('Angemeldet als techniker · questlog.example.com'),
      findsOneWidget,
    );
    await reveal(tester, find.text('ITFlow-Tickets'));
    expect(find.text('2 Kunden · 3 Tickets'), findsOneWidget);
    expect(find.text('Stand 01.12.2026, 09:00 Uhr'), findsOneWidget);
    // Only the refresh token is kept, never the password.
    expect(secrets.values.values, contains(server.refresh));
    expect(secrets.values.values, isNot(contains('richtig')));

    await tester.tap(find.byTooltip('Jetzt abgleichen'));
    await settleAsync(tester);
    expect(server.requests, contains('POST /api/v1/itflow/sync'));
    await dismissSnack(tester);

    await tester.tap(find.text('ITFlow-Tickets'));
    await settleAsync(tester);
    expect(find.text('TKT-10 · Drucker tauschen'), findsOneWidget);
    expect(find.text('TKT-11 · VPN einrichten'), findsOneWidget);

    await tester.enterText(find.widgetWithText(TextField, 'Suchen'), 'vpn');
    await tester.pumpAndSettle();
    expect(find.text('TKT-10 · Drucker tauschen'), findsNothing);
    await tester.enterText(find.widgetWithText(TextField, 'Suchen'), '');
    await tester.pumpAndSettle();

    await tester.tap(find.text('TKT-10 · Drucker tauschen'));
    await tester.pumpAndSettle();
    expect(find.text('Zeit buchen'), findsOneWidget);
    expect(find.text('= 1 AE'), findsOneWidget);
    await tester.tap(find.byTooltip('Eine AE mehr'));
    await tester.pumpAndSettle();
    expect(find.text('= 2 AE'), findsOneWidget);

    // A note is required.
    await tester.tap(find.text('Buchen'));
    await tester.pumpAndSettle();
    expect(
      find.text('Bitte kurz beschreiben, was gemacht wurde.'),
      findsOneWidget,
    );
    expect(server.bookings, isEmpty);

    await tester.enterText(
      find.widgetWithText(TextField, 'Was wurde gemacht?'),
      'Toner getauscht',
    );
    await tester.tap(find.text('Buchen'));
    await settleAsync(tester);
    expect(find.text('20 min auf TKT-10 gebucht.'), findsOneWidget);
    expect(server.bookings.single['ticket_id'], 10);
    expect(server.bookings.single['minutes'], 20);
    expect(server.bookings.single['note'], 'Toner getauscht');
    await dismissSnack(tester);

    await tester.tap(find.byType(BackButton));
    await settleAsync(tester);
    final refreshToken = server.refresh;
    await tester.ensureVisible(find.widgetWithText(TextButton, 'Abmelden'));
    await tester.pumpAndSettle();
    await tester.tap(find.widgetWithText(TextButton, 'Abmelden'));
    await tester.pumpAndSettle();
    await tester.tap(inDialog(find.widgetWithText(FilledButton, 'Abmelden')));
    await settleAsync(tester);
    expect(find.text('Nicht angemeldet. Nötig für ITFlow.'), findsOneWidget);
    expect(server.requests.last, 'POST /api/v1/auth/logout');
    expect(secrets.values.values, isNot(contains(refreshToken)));

    await closeTestApp(tester, db);
  });

  testWidgets('a wrong password is shown and nothing is stored', (
    tester,
  ) async {
    await openConnections(tester);
    await signIn(tester, password: 'falsch');
    expect(
      inDialog(find.text('Benutzername oder Passwort stimmt nicht.')),
      findsOneWidget,
    );
    expect(secrets.values, isEmpty);

    await tester.tap(inDialog(find.text('Abbrechen')));
    await tester.pumpAndSettle();
    expect(find.text('Nicht angemeldet. Nötig für ITFlow.'), findsOneWidget);

    await closeTestApp(tester, db);
  });

  testWidgets('a refused booking keeps its ID for the next attempt', (
    tester,
  ) async {
    await openConnections(tester);
    await signIn(tester);
    await reveal(tester, find.text('ITFlow-Tickets'));
    await tester.tap(find.text('ITFlow-Tickets'));
    await settleAsync(tester);
    await tester.tap(find.text('TKT-11 · VPN einrichten'));
    await tester.pumpAndSettle();
    await tester.enterText(
      find.widgetWithText(TextField, 'Was wurde gemacht?'),
      'Zugang eingerichtet',
    );

    server.bookingError = 'ticket_closed';
    await tester.tap(find.text('Buchen'));
    await settleAsync(tester);
    expect(
      find.text(
        'Das Ticket ist geschlossen. Darauf lässt sich keine Zeit buchen.',
      ),
      findsOneWidget,
    );

    server.bookingError = null;
    await tester.tap(find.text('Buchen'));
    await settleAsync(tester);
    expect(find.text('10 min auf TKT-11 gebucht.'), findsOneWidget);
    expect(server.bookings, hasLength(2));
    expect(server.bookings[1]['booking_id'], server.bookings[0]['booking_id']);

    await closeTestApp(tester, db);
  });
}
