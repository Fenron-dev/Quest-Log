import 'package:flutter_test/flutter_test.dart';
import 'package:quest_log/core/api/api_client.dart';
import 'package:quest_log/features/itflow/itflow_api.dart';

import '../../helpers/fake_server.dart';

final _server = Uri.parse('https://questlog.example.com');

void main() {
  group('normalizeServerUrl', () {
    test('adds https and drops trailing slashes', () {
      expect(
        normalizeServerUrl('questlog.example.com').toString(),
        'https://questlog.example.com',
      );
      expect(
        normalizeServerUrl(' https://QuestLog.Example.com/ ').toString(),
        'https://questlog.example.com',
      );
      expect(
        normalizeServerUrl('https://questlog.example.com:8443/ql/').toString(),
        'https://questlog.example.com:8443/ql',
      );
    });

    test('rejects anything but a plain https address', () {
      for (final bad in [
        '',
        '   ',
        'http://questlog.example.com',
        'ftp://questlog.example.com',
        'https://user:pw@questlog.example.com',
        'https://questlog.example.com/?a=1',
        'https://questlog.example.com/#top',
        'https://',
      ]) {
        expect(normalizeServerUrl(bad), isNull, reason: bad);
      }
    });
  });

  group('ApiClient', () {
    late FakeServer server;
    late MemorySecretStore store;
    late DateTime now;
    late ApiClient client;

    setUp(() {
      server = FakeServer();
      store = MemorySecretStore();
      now = DateTime(2026, 12, 3, 9);
      client = ApiClient(
        store: store,
        transport: server,
        device: 'Test',
        now: () => now,
      );
    });

    test(
      'sign-in keeps server, user and refresh token, not the password',
      () async {
        expect((await client.account()).signedIn, isFalse);
        await client.signIn(_server, 'techniker', 'richtig');

        final account = await client.account();
        expect(account.signedIn, isTrue);
        expect(account.username, 'techniker');
        expect(account.server, _server);
        expect(store.values.values, contains(server.refresh));
        expect(store.values.values, isNot(contains('richtig')));
        expect(store.values.values, isNot(contains(server.access)));

        expect(await client.request('GET', '/api/v1/me'), {
          'username': 'techniker',
        });
        expect(server.refreshCalls, 0);
      },
    );

    test('wrong password is reported and nothing is stored', () async {
      await expectLater(
        client.signIn(_server, 'techniker', 'falsch'),
        throwsA(
          isA<ApiException>()
              .having((e) => e.code, 'code', 'invalid_credentials')
              .having((e) => e.status, 'status', 401),
        ),
      );
      expect(store.values, isEmpty);
    });

    test('an expired access token is refreshed before the request', () async {
      await client.signIn(_server, 'techniker', 'richtig');
      final firstRefresh = server.refresh;
      now = now.add(const Duration(minutes: 16));

      await client.request('GET', '/api/v1/me');
      expect(server.refreshCalls, 1);
      expect(server.requests.last, 'GET /api/v1/me');
      // The server rotated the refresh token; the new one is stored.
      expect(store.values.values, contains(server.refresh));
      expect(store.values.values, isNot(contains(firstRefresh)));
    });

    test('a rejected access token is refreshed once and retried', () async {
      await client.signIn(_server, 'techniker', 'richtig');
      server.expireAccess();

      expect(await client.request('GET', '/api/v1/me'), isNotNull);
      expect(server.refreshCalls, 1);
      expect(server.requests, [
        'POST /api/v1/auth/login',
        'GET /api/v1/me',
        'POST /api/v1/auth/refresh',
        'GET /api/v1/me',
      ]);
    });

    test('parallel requests share one refresh', () async {
      await client.signIn(_server, 'techniker', 'richtig');
      now = now.add(const Duration(hours: 1));

      await Future.wait([
        client.request('GET', '/api/v1/me'),
        client.request('GET', '/api/v1/itflow/status'),
        client.request('GET', '/api/v1/itflow/clients'),
      ]);
      expect(server.refreshCalls, 1);
    });

    test(
      'a refused refresh ends the session but keeps server and user',
      () async {
        var signedOut = 0;
        client.onSignedOut = () => signedOut++;
        await client.signIn(_server, 'techniker', 'richtig');
        server
          ..expireAccess()
          ..refresh = null;

        await expectLater(
          client.request('GET', '/api/v1/me'),
          throwsA(
            isA<ApiException>().having(
              (e) => e.code,
              'code',
              ApiException.signedOut,
            ),
          ),
        );
        expect(signedOut, 1);
        final account = await client.account();
        expect(account.signedIn, isFalse);
        expect(account.server, _server);
        expect(account.username, 'techniker');
      },
    );

    test('server errors keep their code and message', () async {
      await client.signIn(_server, 'techniker', 'richtig');
      server.bookingError = 'itflow_rejected';
      await expectLater(
        client.request(
          'POST',
          '/api/v1/itflow/tickets/10/time',
          body: {'booking_id': 'x', 'minutes': 10, 'note': 'Test'},
        ),
        throwsA(
          isA<ApiException>()
              .having((e) => e.code, 'code', 'itflow_rejected')
              .having((e) => e.status, 'status', 422)
              .having((e) => e.message, 'message', 'Ticket is closed'),
        ),
      );
      await expectLater(
        client.request('GET', '/does/not/exist'),
        throwsA(isA<ApiException>().having((e) => e.code, 'code', 'not_found')),
      );
    });

    test('answers that are not JSON count as a foreign server', () async {
      final foreign = _StaticTransport(
        const HttpResult(200, '<html>Hallo</html>'),
      );
      final other = ApiClient(store: store, transport: foreign);
      await expectLater(
        other.signIn(_server, 'techniker', 'richtig'),
        throwsA(
          isA<ApiException>().having(
            (e) => e.code,
            'code',
            ApiException.badResponse,
          ),
        ),
      );
    });

    test('sign-out tells the server and works offline too', () async {
      await client.signIn(_server, 'techniker', 'richtig');
      await client.signOut();
      expect(server.requests.last, 'POST /api/v1/auth/logout');
      expect((await client.account()).signedIn, isFalse);

      await client.signIn(_server, 'techniker', 'richtig');
      server.offline = true;
      await client.signOut();
      expect((await client.account()).signedIn, isFalse);
    });

    test('sign-out after the server ended the session stays quiet', () async {
      var signedOut = 0;
      client.onSignedOut = () => signedOut++;
      await client.signIn(_server, 'techniker', 'richtig');
      server
        ..expireAccess()
        ..refresh = null;
      now = now.add(const Duration(hours: 1));

      await client.signOut();
      expect(signedOut, 0);
      expect(client.onSignedOut, isNotNull);
      expect((await client.account()).signedIn, isFalse);
    });

    test('requests without a sign-in fail with signed_out', () async {
      await expectLater(
        client.request('GET', '/api/v1/me'),
        throwsA(
          isA<ApiException>().having(
            (e) => e.code,
            'code',
            ApiException.signedOut,
          ),
        ),
      );
      expect(server.requests, isEmpty);
    });
  });

  group('ItflowApi', () {
    test('reads status, clients and tickets and books time', () async {
      final server = FakeServer();
      final client = ApiClient(store: MemorySecretStore(), transport: server);
      await client.signIn(_server, 'techniker', 'richtig');
      final api = ItflowApi(client);

      final status = await api.status();
      expect(status.configured, isTrue);
      expect(status.clients, 2);
      expect(status.lastSuccess, DateTime(2026, 12, 1, 9));

      final clients = await api.clients();
      expect(clients.map((c) => c.name), ['Beispiel GmbH', 'Muster AG']);

      final tickets = await api.tickets(clientId: 2);
      expect(tickets.single.number, 'TKT-11');
      expect(tickets.single.open, isTrue);

      final id = newBookingId();
      final receipt = await api.bookTime(
        bookingId: id,
        ticketId: 10,
        minutes: 20,
        note: 'Toner getauscht',
      );
      expect(receipt.replyId, 501);
      expect(server.bookings.single, {
        'ticket_id': 10,
        'booking_id': id,
        'minutes': 20,
        'note': 'Toner getauscht',
      });
      expect(await api.requestSync(), isTrue);
      expect(await api.requestSync(), isFalse);
    });

    test('booking IDs are random version 4 UUIDs', () {
      final pattern = RegExp(
        r'^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$',
      );
      final ids = {for (var i = 0; i < 50; i++) newBookingId()};
      expect(ids, hasLength(50));
      expect(ids.every(pattern.hasMatch), isTrue);
    });
  });
}

class _StaticTransport implements HttpTransport {
  _StaticTransport(this.result);

  final HttpResult result;

  @override
  Future<HttpResult> send(
    String method,
    Uri url, {
    Map<String, String> headers = const {},
    String? body,
  }) async => result;

  @override
  void close() {}
}
