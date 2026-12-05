import type { Deploy } from '../../../lib/utils/api';
import type { Messages } from '../../../locales/en';
import { useNow } from '../../../lib/utils/clock';
import { describeFailedStep, describeState, stateTone } from '../../../lib/utils/deploy-states';
import { formatDuration } from '../../../lib/utils/duration';
import { useFormatTime, useMessages } from '../../../lib/utils/locale';
import { RollbackAction } from './rollback-action';

type DeployListProps = {
	appName: string;
	deploys: Deploy[];
	shownDeployID: number | undefined;
	onSelect: (deployID: number) => void;
	onRollBack: () => void;
};

export function DeployList({ appName, deploys, shownDeployID, onSelect, onRollBack }: DeployListProps) {
	const messages = useMessages().app.deploys;

	if (deploys.length === 0) {
		return <p className="muted">{messages.empty}</p>;
	}

	return (
		<ul className="t-rows plain" aria-label={messages.caption}>
			{deploys.map((deploy) => (
				<DeployRow
					key={deploy.id}
					appName={appName}
					deploy={deploy}
					isShown={deploy.id === shownDeployID}
					onSelect={onSelect}
					onRollBack={onRollBack}
				/>
			))}
		</ul>
	);
}

type DeployRowProps = {
	appName: string;
	deploy: Deploy;
	isShown: boolean;
	onSelect: (deployID: number) => void;
	onRollBack: () => void;
};

function DeployRow({ appName, deploy, isShown, onSelect, onRollBack }: DeployRowProps) {
	const messages = useMessages();
	const formatTime = useFormatTime();
	const queuedAt = new Date(deploy.queuedAt * 1000);
	const hasCommit = deploy.commitSha !== '';
	const isFailed = deploy.state === 'failed';
	const stateText = isFailed
		? `${describeState(deploy.state, messages.deployStates)} ${describeFailedStep(deploy.failedStep, messages.deployStates)}`.trim()
		: describeState(deploy.state, messages.deployStates);

	return (
		<li className={isShown ? 't-row sel' : 't-row'}>
			<span className="name">
				{hasCommit ? (
					<span>
						<span className="mono-s">{deploy.commitSha.slice(0, 12)}</span> {deploy.commitMessage}
					</span>
				) : (
					messages.app.deploys.commitNotFetched
				)}
			</span>
			<span className={`t-state ${stateTone(deploy.state)}`}>{stateText}</span>
			<div className="meta row">
				<span>
					<time dateTime={queuedAt.toISOString()}>{formatTime(queuedAt)}</time> · <span>{describeTrigger(deploy, messages.app.deploys.triggers)}</span>
					<DeployDuration deploy={deploy} />
				</span>
				<button className="t-btn secondary sm" type="button" onClick={() => onSelect(deploy.id)} aria-pressed={isShown}>
					{messages.app.deploys.showLog}
				</button>
				<RollbackAction appName={appName} deploy={deploy} onRollBack={onRollBack} />
				{isFailed && deploy.reason && <p>{deploy.reason}</p>}
			</div>
		</li>
	);
}

/** How long a finished deploy took, or how long an unfinished one has waited or run so far. */
function DeployDuration({ deploy }: { deploy: Deploy }) {
	const messages = useMessages().app.deploys.duration;
	const isQueued = deploy.state === 'queued';
	const isRunning = deploy.state === 'building' || deploy.state === 'starting';

	if (isQueued) {
		return <OngoingDuration since={deploy.queuedAt} describe={messages.waiting} />;
	}
	if (isRunning) {
		return <OngoingDuration since={deploy.startedAt} describe={messages.running} />;
	}

	// A deploy replaced or interrupted before the agent took it never started.
	const hasRun = deploy.startedAt > 0 && deploy.finishedAt >= deploy.startedAt;
	if (!hasRun) {
		return null;
	}

	const took = formatDuration((deploy.finishedAt - deploy.startedAt) * 1000);
	return <span> · {messages.took(took)}</span>;
}

type OngoingDurationProps = {
	/** Seconds since the epoch, as the API sends it. */
	since: number;
	describe: (duration: string) => string;
};

/** A duration that counts up every second, kept apart so finished rows don't re-render. */
function OngoingDuration({ since, describe }: OngoingDurationProps) {
	const now = useNow();
	const elapsed = formatDuration(now - since * 1000);

	return <span> · {describe(elapsed)}</span>;
}

/** What queued a deploy, in words, naming the pusher of a push. */
function describeTrigger(deploy: Deploy, messages: Messages['app']['deploys']['triggers']): string {
	if (deploy.trigger === 'push') {
		return deploy.pushedBy ? messages.pushBy(deploy.pushedBy) : messages.push;
	}
	if (deploy.trigger === 'rollback') {
		return messages.rollback(deploy.rollbackOf);
	}

	return messages[deploy.trigger];
}
