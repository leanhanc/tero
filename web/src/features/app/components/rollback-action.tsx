import { useState } from 'react';

import { type Deploy, errorMessage, type RollbackBlocker, rollBack } from '../../../lib/utils/api';
import { useMessages } from '../../../lib/utils/locale';

type RollbackActionProps = {
	appName: string;
	deploy: Deploy;
	onRollBack: () => void;
};

/**
 * Rolls the app back to an earlier release after the admin confirms, or says
 * why it can't. The live release and unsuccessful deploys say nothing: their
 * state already tells.
 */
export function RollbackAction({ appName, deploy, onRollBack }: RollbackActionProps) {
	const messages = useMessages().app.deploys.rollback;

	if (deploy.canRollBack) {
		return <RollbackConfirmation appName={appName} deployID={deploy.id} onRollBack={onRollBack} />;
	}

	const explanations: Partial<Record<RollbackBlocker, string>> = messages.blockers;
	const explanation = explanations[deploy.rollbackBlocker];
	if (!explanation) {
		return null;
	}

	return <p className="muted">{explanation}</p>;
}

type RollbackConfirmationProps = {
	appName: string;
	deployID: number;
	onRollBack: () => void;
};

function RollbackConfirmation({ appName, deployID, onRollBack }: RollbackConfirmationProps) {
	const allMessages = useMessages();
	const messages = allMessages.app.deploys.rollback;
	const [isConfirming, setIsConfirming] = useState(false);
	const [isSubmitting, setIsSubmitting] = useState(false);
	const [error, setError] = useState('');

	const confirmRollback = async () => {
		setIsSubmitting(true);
		setError('');

		try {
			await rollBack(appName, deployID);
			setIsConfirming(false);
			onRollBack();
		} catch (rollbackError) {
			setError(errorMessage(rollbackError, allMessages.errors));
		} finally {
			setIsSubmitting(false);
		}
	};

	if (!isConfirming) {
		return (
			<button className="t-btn secondary sm" type="button" onClick={() => setIsConfirming(true)}>
				{messages.submit}
			</button>
		);
	}

	return (
		<div className="stack" role="group" aria-label={messages.confirm}>
			<p>
				<strong>{messages.confirm}</strong> {messages.explanation}
			</p>
			<div className="row">
				<button className="t-btn sm" type="button" onClick={confirmRollback} disabled={isSubmitting}>
					{messages.confirmSubmit}
				</button>
				<button className="t-btn secondary sm" type="button" onClick={() => setIsConfirming(false)} disabled={isSubmitting}>
					{messages.cancel}
				</button>
			</div>
			{error && (
				<p className="t-error" role="alert">
					{error}
				</p>
			)}
		</div>
	);
}
