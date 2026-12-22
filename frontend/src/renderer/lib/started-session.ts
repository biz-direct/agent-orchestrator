/** The session a spawn answer started; none when the start was queued instead (202). */
export function startedSession<T extends object>(data: T | undefined): (T extends { session: infer S } ? S : never) | undefined {
	if (!data || !("session" in data)) return undefined;
	return (data as { session: T extends { session: infer S } ? S : never }).session;
}
