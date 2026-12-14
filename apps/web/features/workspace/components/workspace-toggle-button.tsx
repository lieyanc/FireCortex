"use client";

import { PanelRightClose, PanelRightOpen } from "lucide-react";
import { useTranslations } from "next-intl";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { cn } from "@/lib/utils";
import { useFeature } from "@/shared/capabilities";

export type WorkspaceToggleButtonProps = {
  open: boolean;
  running?: boolean;
  pendingApprovals?: number;
  className?: string;
  onToggle: () => void;
};

export function WorkspaceToggleButton({
  open,
  running = false,
  pendingApprovals = 0,
  className,
  onToggle,
}: WorkspaceToggleButtonProps) {
  const agentWorkspaceEnabled = useFeature("agentWorkspace");
  const t = useTranslations("workspace");

  if (!agentWorkspaceEnabled) {
    return null;
  }

  const label = open ? t("toggleClose") : t("toggleOpen");

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Button
          type="button"
          variant={open ? "secondary" : "ghost"}
          size="sm"
          aria-label={label}
          aria-pressed={open}
          className={cn(
            "relative h-8 gap-1.5 rounded-lg px-2 text-xs text-muted-foreground shadow-none hover:bg-muted hover:text-foreground",
            open && "text-foreground",
            className,
          )}
          onClick={onToggle}
        >
          {open ? (
            <PanelRightClose className="size-4 stroke-[1.8]" />
          ) : (
            <PanelRightOpen className="size-4 stroke-[1.8]" />
          )}
          <span className="hidden sm:inline">{t("title")}</span>
          {pendingApprovals > 0 ? (
            <span className="inline-flex min-w-4 items-center justify-center rounded-full bg-destructive px-1 text-[10px] font-semibold leading-4 text-destructive-foreground">
              {pendingApprovals}
            </span>
          ) : running ? (
            <span className="size-2 animate-pulse rounded-full bg-primary" />
          ) : null}
        </Button>
      </TooltipTrigger>
      <TooltipContent side="bottom" align="end" sideOffset={6}>
        {label}
      </TooltipContent>
    </Tooltip>
  );
}
