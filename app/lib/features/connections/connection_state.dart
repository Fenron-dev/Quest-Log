import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/api/api_client.dart';

/// The sign-in at the Quest-Log server.
class ConnectionNotifier extends AsyncNotifier<ServerAccount> {
  @override
  Future<ServerAccount> build() async {
    final client = ref.watch(apiClientProvider);
    // The server can end the session (password reset, token reuse).
    client.onSignedOut = ref.invalidateSelf;
    ref.onDispose(() {
      client.onSignedOut = null;
    });
    return client.account();
  }

  /// Throws [ApiException] when the sign-in fails.
  Future<void> signIn(Uri server, String username, String password) async {
    final client = ref.read(apiClientProvider);
    await client.signIn(server, username, password);
    state = AsyncData(await client.account());
  }

  Future<void> signOut() async {
    final client = ref.read(apiClientProvider);
    await client.signOut();
    state = AsyncData(await client.account());
  }
}

final connectionProvider =
    AsyncNotifierProvider<ConnectionNotifier, ServerAccount>(
      ConnectionNotifier.new,
    );

/// German text for an error from the server or the connection to it.
String apiErrorText(Object error) {
  if (error is! ApiException) return 'Unerwarteter Fehler.';
  return switch (error.code) {
    ApiException.network =>
      'Server nicht erreichbar. Bitte Adresse und Internetverbindung prüfen.',
    ApiException.certificate =>
      'Das Zertifikat des Servers wurde nicht akzeptiert. Die Verbindung '
          'wurde abgebrochen.',
    ApiException.badResponse =>
      'Unter dieser Adresse antwortet kein Quest-Log-Server.',
    ApiException.signedOut => 'Nicht mehr angemeldet. Bitte neu anmelden.',
    ApiException.storage =>
      'Der sichere Speicher dieses Geräts ist nicht verfügbar.',
    'invalid_credentials' => 'Benutzername oder Passwort stimmt nicht.',
    'rate_limited' =>
      'Zu viele Versuche. Bitte in ein paar Minuten erneut versuchen.',
    'itflow_not_configured' => 'ITFlow ist auf dem Server nicht eingerichtet.',
    'ticket_unknown' =>
      'Dieses Ticket kennt der Server nicht. Bitte zuerst abgleichen.',
    'ticket_closed' =>
      'Das Ticket ist geschlossen. Darauf lässt sich keine Zeit buchen.',
    'booking_conflict' =>
      'Diese Buchung passt nicht zu einer früheren mit derselben Kennung.',
    'booking_pending' =>
      'Eine frühere Buchung ist ungeklärt. Bitte in ITFlow nachsehen. Fehlt '
          'die Zeit dort, buche sie neu.',
    'booking_unknown' =>
      'Unklar, ob ITFlow die Zeit gespeichert hat. Bitte in ITFlow '
          'nachsehen, bevor du erneut buchst.',
    'itflow_rejected' =>
      (error.message ?? '').isEmpty
          ? 'ITFlow hat die Buchung abgelehnt.'
          : 'ITFlow hat die Buchung abgelehnt: ${error.message}',
    'itflow_unauthorized' => 'ITFlow lehnt den API-Schlüssel des Servers ab.',
    'itflow_forbidden' => 'Dem API-Schlüssel fehlen Rechte in ITFlow.',
    'itflow_outdated' =>
      'Die ITFlow-Version ist zu alt, eine benötigte Funktion fehlt.',
    _ => 'Der Server meldet einen Fehler (${error.code}).',
  };
}
