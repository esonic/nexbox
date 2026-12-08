import { useRef, useEffect, useLayoutEffect, useState, useCallback, memo, useMemo } from "react";
import { Circle, Clock, Wrench, MessageSquare, Loader2, ArrowDown, ChevronUp } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ChatMessage, CopyButton, ForkButton, extractPlainText, stripAllNextActions } from "@/components/chat/ChatMessage";
import { ErrorBoundary } from "@/components/ErrorBoundary";
import { ChatInput } from "@/components/chat/ChatInput";
import type { WorktreeSelectorProps } from "@/components/chat/WorktreeSelector";
import { useChatSession } from "@/hooks/useChatSession";
import { gitApi, sessionsApi } from "@/lib/api";
import { useAppStore } from "@/stores/app";
import { UNASSIGNED_PROJECT } from "@/lib/constants";
import { formatDuration, formatMessageTime } from "@/lib/format";
import { cn } from "@/lib/utils";
import { isSystemNotice } from "@/lib/systemNotice";
import type { Session, Project, ChatMessage as ChatMessageType } from "@/types";

const MessageFooter = memo(function MessageFooter({
  message, canFork, forkLatestOnly, forkUnavailableReason,
}: {
  message: ChatMessageType;
  canFork: boolean;
  forkLatestOnly?: boolean;
  forkUnavailableReason?: string;
}) {
  // Suggestions are rendered as chips and should not be included when copying.
  const plainText = useMemo(() => stripAllNextActions(extractPlainText(message.parts)), [message.parts]);

  if (message.isStreaming || isSystemNotice(message)) return null;

  const isUser = message.role === "user";
  const { metadata, parts } = message;
  const showStats = !isUser && metadata?.durationMs != null && metadata.durationMs > 0;
  const toolCallCount = showStats ? (metadata.toolCalls ?? parts.filter((p) => p.type === "tool_use").length) : 0;
  const totalTokens = showStats ? (metadata.inputTokens || 0) + (metadata.outputTokens || 0) : 0;
  const timestamp = formatMessageTime(message.created_at);

  if (!showStats && !plainText && !timestamp) return null;

  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1 mt-1 text-[11px] text-muted-foreground/60 min-w-0",
        isUser && "justify-end",
      )}
    >
      {showStats && (
        <>
          <span className="inline-flex items-center gap-1 whitespace-nowrap">
            <Circle className="h-2 w-2 fill-green-500/50 text-green-500/50" />
            Completed
          </span>
          <span className="inline-flex items-center gap-1 whitespace-nowrap">
            <Clock className="h-3 w-3" />
            {formatDuration(metadata.durationMs!)}
          </span>
          {toolCallCount > 0 && (
            <span className="inline-flex items-center gap-1 whitespace-nowrap">
              <Wrench className="h-3 w-3" />
              {toolCallCount} tool calls
            </span>
          )}
          {totalTokens > 0 && (
            <span className="inline-flex items-center gap-1 whitespace-nowrap">
              <MessageSquare className="h-3 w-3" />
              {totalTokens.toLocaleString()} tokens
            </span>
          )}
          {metadata.totalCostUsd ? (
            <span className="inline-flex items-center gap-1 whitespace-nowrap">
              $
              {metadata.totalCostUsd < 0.01
                ? metadata.totalCostUsd.toFixed(4)
                : metadata.totalCostUsd.toFixed(2)}
            </span>
          ) : null}
        </>
      )}
      <div className="ml-auto flex items-center gap-1.5 opacity-0 group-hover/msg:opacity-100 transition-opacity shrink-0">
        {timestamp && <span className="tabular-nums">{timestamp}</span>}
        {plainText && <CopyButton text={plainText} />}
        <ForkButton
          message={message}
          supported={canFork}
          latestOnly={forkLatestOnly}
          unavailableReason={forkUnavailableReason}
        />
      </div>
    </div>
  );
});

interface ChatPanelProps {
  session: Session;
  project: Project | null;
  worktree?: WorktreeSelectorProps;
  onMessageSent?: () => void;
}

export function ChatPanel({ session, project, worktree, onMessageSent }: ChatPanelProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const messagesEndRef = useRef<HTMLDivElement>(null);
  const [isAtBottom, setIsAtBottom] = useState(true);
  const shouldFollowRef = useRef(true);
  const prevScrollHeightRef = useRef(0);

  const {
    messages,
    isStreaming,
    isConnected,
    loadingHistory,
    loadingMore,
    loadMoreError,
    hasMore,
    pendingQuestion,
    pendingTodo,
    pendingUserInput,
    sendToolResponse,
    agentName,
    capabilities,
    modelName,
    effort,
    availableAgents,
    availableModels,
    availableModelInfos,
    pickedTasks,
    pickedAssets,
    pickedWorkflows,
    pickedComments,
    sessionHasMessages,
    messageQueue,
    richQueue,
    sendMessage,
    handleStop,
    handleChangeAgent,
    handleChangeModel,
    handleChangeEffort,
    sendQueuedNow,
    removeQueued,
    editQueued,
    sendRichQueuedNow,
    removeRichQueued,
    editRichQueued,
    removePickedTask,
    removePickedAsset,
    removePickedWorkflow,
    clearPickedComments,
    loadMoreMessages,
  } = useChatSession({ session });

  const latestForkReply = useMemo(() => {
    if (!capabilities.fork_latest_only) return undefined;
    for (let i = messages.length - 1; i >= 0; i--) {
      const message = messages[i];
      if (message.role === "system" || message.metadata?.interjected) continue;
      return message.role === "assistant" ? message.id : undefined;
    }
    return undefined;
  }, [capabilities.fork_latest_only, messages]);

  const scrollToBottom = useCallback((behavior: ScrollBehavior = "instant") => {
    messagesEndRef.current?.scrollIntoView({ behavior });
  }, []);

  // Reading gestures clear the dot; automatic scrolling as replies arrive
  // must leave it intact when the user hasn't interacted with the messages.
  const markViewedSessionRead = useCallback(() => {
    const store = useAppStore.getState();
    if (!document.hidden && store.activeSessionId === session.id && store.unreadSessions[session.id]) {
      store.markSessionRead(session.id);
    }
  }, [session.id]);

  useLayoutEffect(() => {
    prevScrollHeightRef.current = 0;
    shouldFollowRef.current = true;
    setIsAtBottom(true);
  }, [session.id]);

  const handleScroll = useCallback(() => {
    const el = containerRef.current;
    if (!el) return;
    const threshold = 80;
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < threshold;
    setIsAtBottom(atBottom);
    shouldFollowRef.current = atBottom;
  }, []);

  const handleLoadMore = useCallback(() => {
    if (loadingMore) return;
    shouldFollowRef.current = false;
    const el = containerRef.current;
    if (el) prevScrollHeightRef.current = el.scrollHeight;
    void loadMoreMessages();
  }, [loadingMore, loadMoreMessages]);

  // Restore the viewport before paint; browser scroll anchoring is disabled
  // on this container so it cannot apply the same adjustment a second time.
  useLayoutEffect(() => {
    const el = containerRef.current;
    if (!el || loadingMore || !prevScrollHeightRef.current) return;
    el.scrollTop += el.scrollHeight - prevScrollHeightRef.current;
    prevScrollHeightRef.current = 0;
  }, [messages, loadingMore, hasMore, loadMoreError]);

  // Auto-scroll on new messages or after history loads
  useEffect(() => {
    if (loadingHistory) return;
    const el = containerRef.current;
    // If content doesn't overflow, we're always at bottom
    if (el && el.scrollHeight <= el.clientHeight) {
      setIsAtBottom(true);
      return;
    }
    if (shouldFollowRef.current) {
      requestAnimationFrame(() => {
        if (shouldFollowRef.current) scrollToBottom();
      });
    }
  }, [messages, loadingHistory, scrollToBottom]);

  const hasProject = !!project;
  const hasGitRepo = !!project?.git_repo_path;
  const setGitDiffStats = useAppStore((s) => s.setGitDiffStats);
  const gitDiffStats = useAppStore((s) => s.gitDiffStats);
  const setSessions = useAppStore((s) => s.setSessions);
  const sessions = useAppStore((s) => s.sessions);

  const projectId = project?.id;
  const projectGitRepo = project?.git_repo_path;
  const worktreeSessionId = session.worktree_mode === "worktree" ? session.id : undefined;
  const diffStatsRequestRef = useRef(0);

  const fetchWorkspaceGitSummary = useCallback(async () => {
    if (!projectGitRepo || !projectId) return;
    const request = ++diffStatsRequestRef.current;
    try {
      const data = await gitApi.workspaceStatus(projectId, worktreeSessionId);
      if (request !== diffStatsRequestRef.current) return;
      setGitDiffStats({
        files: [],
        total_files: data.summary.total_files,
        insertions: data.summary.insertions,
        deletions: data.summary.deletions,
        stats_included: data.summary.stats_included,
        repository_count: data.summary.repository_count,
      });
    } catch {
      // silently ignore polling errors
    }
  }, [projectId, projectGitRepo, worktreeSessionId, setGitDiffStats]);

  useEffect(() => {
    const requestRef = diffStatsRequestRef;
    requestRef.current++;
    setGitDiffStats(null);
    if (!hasGitRepo) return;
    fetchWorkspaceGitSummary();
    // Skip the poll while the tab is hidden; refresh once when it comes back.
    const poll = () => { if (!document.hidden) fetchWorkspaceGitSummary(); };
    const interval = setInterval(poll, 10_000);
    document.addEventListener("visibilitychange", poll);
    return () => {
      requestRef.current++;
      clearInterval(interval);
      document.removeEventListener("visibilitychange", poll);
    };
  }, [hasGitRepo, fetchWorkspaceGitSummary, setGitDiffStats]);

  // Refresh the cheap workspace summary when streaming stops (the selected
  // Git panel owns repository-scoped line statistics).
  const prevStreaming = useRef(isStreaming);
  useEffect(() => {
    if (prevStreaming.current && !isStreaming) {
      if (hasGitRepo) {
        const timer = setTimeout(fetchWorkspaceGitSummary, 2000);
        return () => clearTimeout(timer);
      }
      // Refresh session to pick up worktree_path set during first message
      if (session.worktree_mode === "worktree" && !session.worktree_path) {
        sessionsApi.get(session.id).then((updated) => {
          setSessions(sessions.map((s) => (s.id === updated.id ? updated : s)));
        }).catch(() => {});
      }
    }
    prevStreaming.current = isStreaming;
  }, [isStreaming, hasGitRepo, fetchWorkspaceGitSummary, session, sessions, setSessions]);

  const handleOpenGit = useCallback(() => {
    window.dispatchEvent(new CustomEvent("open-git-panel"));
  }, []);

  const handleSendMessage = useCallback((msg: string, images?: Parameters<typeof sendMessage>[1], features?: Parameters<typeof sendMessage>[2]) => {
    sendMessage(msg, images, features);
    shouldFollowRef.current = true;
    onMessageSent?.();
  }, [sendMessage, onMessageSent]);

  return (
    <div className="flex flex-col flex-1 min-h-0 relative">
      {/* Messages area */}
      <div
        ref={containerRef}
        onScroll={handleScroll}
        onWheel={(event) => { if (event.deltaY !== 0) markViewedSessionRead(); }}
        onTouchMove={markViewedSessionRead}
        onKeyDown={(event) => {
          if (event.target === event.currentTarget &&
              ["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(event.key)) {
            markViewedSessionRead();
          }
        }}
        onPointerDown={(event) => {
          const el = event.currentTarget;
          if (event.target === el && el.scrollHeight > el.clientHeight &&
              event.clientX >= el.getBoundingClientRect().left + el.clientWidth) {
            markViewedSessionRead();
          }
        }}
        tabIndex={0}
        className="flex-1 min-h-0 overflow-y-auto overflow-x-hidden"
        style={{ overflowAnchor: "none" }}
      >
        <div className="flex flex-col min-w-0 gap-6 flex-1 max-w-4xl mx-auto px-4 pt-4 pb-4">
          {!loadingHistory && hasMore && (
            <div className="flex flex-col items-center gap-1 py-1">
              <Button
                variant="ghost"
                size="sm"
                onClick={handleLoadMore}
                disabled={loadingMore}
                className="h-8 gap-1.5 text-xs font-normal text-muted-foreground"
              >
                {loadingMore ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ChevronUp className="h-3.5 w-3.5" />}
                {loadingMore ? "Loading earlier messages…" : loadMoreError ? "Retry loading earlier messages" : "Load earlier messages"}
              </Button>
              {loadMoreError && <p role="status" className="text-xs text-muted-foreground">Couldn’t load messages. Please try again.</p>}
            </div>
          )}
          {loadingHistory ? (
            <div className="flex flex-col items-center justify-center py-20">
              <Loader2 className="h-8 w-8 animate-spin text-muted-foreground" />
              <p className="text-sm text-muted-foreground mt-2">Loading chat history...</p>
            </div>
          ) : messages.length === 0 ? (
            <div className="flex flex-col items-center justify-center min-h-[60vh]">
              <div className="flex flex-col gap-2 items-center">
                <h2 className="text-2xl font-semibold tracking-tight">Hello there!</h2>
                <p className="text-muted-foreground text-lg">
                  {hasProject ? "How can I help you today?" : "Select a project to get started."}
                </p>
                {hasProject && project && project.name !== UNASSIGNED_PROJECT && (
                  <p className="mt-2 text-[11px] font-medium uppercase tracking-[0.18em] text-muted-foreground/50">
                    Project · {project.name}
                  </p>
                )}
              </div>
            </div>
          ) : (
            <>
              <div data-messages="" className="flex flex-col gap-6">
                {messages.map((msg, index) => (
                  <ErrorBoundary key={msg.id}>
                    <div className="group/msg">
                      <ChatMessage message={msg} isLatest={index === messages.length - 1} latestMessageId={messages[messages.length - 1]?.id} />
                      <MessageFooter
                        message={msg}
                        canFork={capabilities.fork}
                        forkLatestOnly={capabilities.fork_latest_only}
                        forkUnavailableReason={capabilities.fork_latest_only
                          ? latestForkReply !== msg.id
                            ? "This agent can only fork from its latest completed reply."
                            : isStreaming ? "Wait for the current turn to finish before forking." : undefined
                          : undefined}
                      />
                    </div>
                  </ErrorBoundary>
                ))}
              </div>
            </>
          )}
          <div ref={messagesEndRef} />
        </div>

        {/* Scroll to bottom button */}
        {!isAtBottom && messages.length > 0 && (
          <div className="sticky bottom-2 flex justify-center pointer-events-none" style={{ marginTop: -40 }}>
            <Button
              variant="outline"
              size="icon-sm"
              onClick={() => { markViewedSessionRead(); scrollToBottom("smooth"); shouldFollowRef.current = true; }}
              className="rounded-full shadow-md text-muted-foreground pointer-events-auto"
            >
              <ArrowDown />
            </Button>
          </div>
        )}
      </div>

      {/* Input area */}
      <ChatInput
        sessionId={session.id}
        isConnected={isConnected}
        isStreaming={isStreaming}
        agentName={agentName}
        canInterject={capabilities.interject}
        modelName={modelName}
        effort={effort}
        availableAgents={availableAgents}
        availableModels={availableModels}
        availableModelInfos={availableModelInfos}
        sessionHasMessages={sessionHasMessages}
        canChangeModel={!sessionHasMessages || capabilities.model_switch_mode !== "new_session_only"}
        worktree={worktree}
        pickedTasks={pickedTasks}
        pickedAssets={pickedAssets}
        pickedWorkflows={pickedWorkflows}
        pendingQuestion={pendingQuestion}
        pendingTodo={pendingTodo}
        pendingUserInput={pendingUserInput}
        onSendToolResponse={sendToolResponse}
        gitDiffStats={gitDiffStats}
        onSend={handleSendMessage}
        onStop={handleStop}
        onChangeAgent={handleChangeAgent}
        onChangeModel={handleChangeModel}
        onChangeEffort={handleChangeEffort}
        onRemovePickedTask={removePickedTask}
        onRemovePickedAsset={removePickedAsset}
        onRemovePickedWorkflow={removePickedWorkflow}
        onOpenGit={hasGitRepo ? handleOpenGit : undefined}
        queue={messageQueue}
        onQueueSendNow={sendQueuedNow}
        onQueueRemove={removeQueued}
        onQueueEdit={editQueued}
        richQueue={richQueue}
        onRichQueueSendNow={sendRichQueuedNow}
        onRichQueueRemove={removeRichQueued}
        onRichQueueEdit={editRichQueued}
        pickedComments={pickedComments}
        onClearPickedComments={clearPickedComments}
      />
    </div>
  );
}
