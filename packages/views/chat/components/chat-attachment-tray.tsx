"use client";

import { useEffect, useRef, useState } from "react";
import { FileImage, FileText, Loader2, RefreshCw, X } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import type { DraftUpload } from "@multica/core/drafts";
import { useT } from "../../i18n";
import { useAttachmentPreview } from "../../editor/attachment-preview-modal";

interface ChatAttachmentTrayProps {
  uploads: DraftUpload[];
  canRetry: (clientUploadId: string) => boolean;
  onRemove: (upload: DraftUpload) => void;
  onRetry: (upload: DraftUpload) => void;
}

function previewUrl(upload: DraftUpload): string | null {
  if (upload.status !== "uploaded") return null;
  const attachment = upload.attachment;
  return (
    attachment.thumbnail_url ||
    attachment.download_url ||
    attachment.markdown_url ||
    attachment.url ||
    null
  );
}

/**
 * Codex-style attachment tray: one horizontal row, 122px tiles, never wraps.
 * Overflow is horizontal scrolling with the scrollbar hidden; edge fades are
 * the only affordance that more attachments sit off-screen.
 */
export function ChatAttachmentTray({
  uploads,
  canRetry,
  onRemove,
  onRetry,
}: ChatAttachmentTrayProps) {
  const { t } = useT("editor");
  const preview = useAttachmentPreview();
  const scrollerRef = useRef<HTMLDivElement>(null);
  const [edges, setEdges] = useState({ left: false, right: false });

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const update = () => {
      setEdges({
        left: scroller.scrollLeft > 1,
        right:
          scroller.scrollLeft + scroller.clientWidth <
          scroller.scrollWidth - 1,
      });
    };
    update();
    scroller.addEventListener("scroll", update, { passive: true });
    const observer =
      typeof ResizeObserver === "function" ? new ResizeObserver(update) : null;
    observer?.observe(scroller);
    return () => {
      scroller.removeEventListener("scroll", update);
      observer?.disconnect();
    };
  }, [uploads]);

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const handleWheel = (event: WheelEvent) => {
      if (Math.abs(event.deltaY) <= Math.abs(event.deltaX)) return;
      const max = scroller.scrollWidth - scroller.clientWidth;
      if (max <= 0) return;
      const next = scroller.scrollLeft + event.deltaY;
      if ((next <= 0 && event.deltaY < 0) || (next >= max && event.deltaY > 0)) {
        return;
      }
      event.preventDefault();
      scroller.scrollLeft = next;
    };
    scroller.addEventListener("wheel", handleWheel, { passive: false });
    return () => scroller.removeEventListener("wheel", handleWheel);
  }, []);

  return (
    <div className="relative min-w-0 px-3 pb-1 pt-2">
      <div
        ref={scrollerRef}
        data-testid="chat-input-draft-uploads"
        aria-label={t(($) => $.upload.attachments_label)}
        role="list"
        className="w-full overflow-x-auto py-1 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      >
        <div className="flex w-max items-end gap-2">
          {uploads.map((upload) => {
            const url = previewUrl(upload);
            const contentType =
              upload.status === "uploaded"
                ? upload.attachment.content_type
                : upload.contentType;
            const isImage = !!url && contentType?.startsWith("image/");
            const uploading = upload.status === "uploading";
            const failed = upload.status === "failed";
            const interrupted = upload.status === "interrupted";

            return (
              <div
                key={upload.clientUploadId}
                role="listitem"
                data-slot="chat-input-draft-upload"
                className="group/attachment relative size-[122px] shrink-0"
              >
                <div className="relative size-full overflow-hidden rounded-2xl border border-surface-border bg-surface-raised">
                  {isImage ? (
                    <button
                      type="button"
                      aria-label={t(($) => $.upload.preview_attachment_named, {
                        filename: upload.filename,
                      })}
                      className="block size-full cursor-zoom-in outline-none focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-solid focus-visible:outline-ring"
                      onMouseDown={(event) => event.preventDefault()}
                      onClick={() => {
                        if (upload.status !== "uploaded") return;
                        preview.tryOpen({
                          kind: "full",
                          attachment: upload.attachment,
                        });
                      }}
                    >
                      <img
                        src={url}
                        alt={upload.filename}
                        className="size-full object-cover"
                      />
                    </button>
                  ) : (
                    <div className="flex size-full flex-col items-center justify-center gap-2 p-3 text-muted-foreground">
                      {contentType?.startsWith("image/") ? (
                        <FileImage aria-hidden className="size-6 shrink-0" />
                      ) : (
                        <FileText aria-hidden className="size-6 shrink-0" />
                      )}
                      <span
                        className="line-clamp-2 w-full break-all text-center text-caption leading-4 text-foreground"
                        title={upload.filename}
                      >
                        {upload.filename}
                      </span>
                    </div>
                  )}

                  {uploading && (
                    <div className="absolute inset-0 flex flex-col items-center justify-center gap-1.5 rounded-[inherit] bg-black/45 text-white backdrop-blur-xs">
                      <Loader2 aria-hidden className="size-5 animate-spin" />
                      <span className="text-[11px] leading-none">
                        {t(($) => $.upload.in_progress)}
                      </span>
                    </div>
                  )}

                  {(failed || interrupted) && (
                    <div className="absolute inset-0 flex flex-col items-center justify-center gap-1.5 rounded-[inherit] bg-surface/90 p-2 text-center backdrop-blur-xs">
                      <span
                        className="text-[11px] font-medium leading-4 text-destructive"
                        title={
                          failed
                            ? upload.error
                            : t(($) => $.upload.interrupted)
                        }
                      >
                        {t(($) => $.upload.failed_short)}
                      </span>
                      {failed && canRetry(upload.clientUploadId) && (
                        <button
                          type="button"
                          className="inline-flex h-6 items-center gap-1 rounded-md px-1.5 text-[11px] font-medium text-foreground outline-none hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-ring"
                          onMouseDown={(event) => event.preventDefault()}
                          onClick={() => onRetry(upload)}
                        >
                          <RefreshCw aria-hidden className="size-3" />
                          {t(($) => $.upload.retry)}
                        </button>
                      )}
                    </div>
                  )}
                </div>

                <button
                  type="button"
                  aria-label={t(($) => $.upload.remove_attachment_named, {
                    filename: upload.filename,
                  })}
                  className={cn(
                    "absolute -right-0.5 -top-0.5 z-10 flex size-5 items-center justify-center rounded-md border border-surface-border bg-surface text-muted-foreground shadow-surface outline-none",
                    "opacity-0 transition-opacity group-hover/attachment:opacity-100 group-focus-within/attachment:opacity-100 focus-visible:opacity-100",
                    "hover:bg-surface-hover hover:text-foreground focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-ring",
                  )}
                  onMouseDown={(event) => event.preventDefault()}
                  onClick={() => onRemove(upload)}
                >
                  <X aria-hidden className="size-3" />
                </button>
              </div>
            );
          })}
        </div>
      </div>

      {edges.left && (
        <div
          aria-hidden
          className="pointer-events-none absolute inset-y-1 left-3 w-6 bg-gradient-to-r from-surface to-transparent"
        />
      )}
      {edges.right && (
        <div
          aria-hidden
          className="pointer-events-none absolute inset-y-1 right-3 w-6 bg-gradient-to-l from-surface to-transparent"
        />
      )}
      {preview.modal}
    </div>
  );
}
