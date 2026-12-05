import { type SubmitEvent, useEffect, useState } from 'react';

import { errorMessage, getServerSettings, saveServerSettings } from '../../../lib/utils/api';
import { useMessages } from '../../../lib/utils/locale';

const minReleasesKept = 1;
const maxReleasesKept = 10;
const choices = Array.from({ length: maxReleasesKept - minReleasesKept + 1 }, (_, index) => minReleasesKept + index);

/** How many of each app's newest successful releases keep their image for rollback. Saving deploys nothing. */
export function ReleasesKeptSetting() {
	const messages = useMessages();
	const [saved, setSaved] = useState<number | null>(null);
	const [draft, setDraft] = useState(0);
	const [error, setError] = useState('');
	const [isSaving, setIsSaving] = useState(false);
	const [hasSaved, setHasSaved] = useState(false);

	useEffect(() => {
		getServerSettings()
			.then((settings) => {
				setSaved(settings.releasesKept);
				setDraft(settings.releasesKept);
			})
			.catch((loadError: unknown) => setError(errorMessage(loadError, messages.errors)));
	}, [messages.errors]);

	if (saved === null) {
		return error ? (
			<p className="t-error" role="alert">
				{error}
			</p>
		) : (
			<p className="muted">{messages.common.loading}</p>
		);
	}

	const isUnchanged = draft === saved;

	const save = async (event: SubmitEvent<HTMLFormElement>) => {
		event.preventDefault();
		setIsSaving(true);
		setError('');
		setHasSaved(false);

		try {
			await saveServerSettings({ releasesKept: draft });
			setSaved(draft);
			setHasSaved(true);
		} catch (saveError) {
			setError(errorMessage(saveError, messages.errors));
		} finally {
			setIsSaving(false);
		}
	};

	return (
		<form className="stack" onSubmit={save}>
			<h2>{messages.settings.releases.heading}</h2>
			<label htmlFor="releases-kept">{messages.settings.releases.label}</label>
			<p className="muted" id="releases-kept-hint">
				{messages.settings.releases.hint}
			</p>
			<select
				className="t-input"
				id="releases-kept"
				value={draft}
				onChange={(event) => setDraft(Number(event.target.value))}
				aria-describedby="releases-kept-hint"
			>
				{choices.map((count) => (
					<option key={count} value={count}>
						{count}
					</option>
				))}
			</select>
			{error && (
				<p className="t-error" role="alert">
					{error}
				</p>
			)}
			{hasSaved && (
				<p className="t-note ok" role="status">
					{messages.settings.releases.saved}
				</p>
			)}
			<div className="row">
				<button className="t-btn secondary" type="submit" disabled={isSaving || isUnchanged}>
					{isSaving ? messages.common.saving : messages.settings.releases.submit}
				</button>
			</div>
		</form>
	);
}
