# Question for the owner: should we tell the order backend team about an order that got stuck forever?

What it is about: placing orders. When a customer accepts a quote, our Quotes service sends the order to the order backend, and a
the order backend background job then writes the order into its Orders and OrderItems tables so it can be provisioned.

What happened: on 11 Dec, the QA tester (QA) found an order that shows in the admin app as "Provision started" and never moves
(her comment on ticket 1001, row 53; her screenshots: qa-53-58/row53-img0.png and row53-img1.png). We found why
(ROW53.md): the order arrived while the order backend on the test environment was being switched to a new version, and for 12 minutes its
database was missing two columns. Writing the order failed. That part was bad luck and is over. But the order backend's
error handling then also failed, so the order was never marked "failed" and nothing retried it. That second part is a
small bug in the order backend's code (OrderWorkflow.cs:225-232) and can happen again on any failed write, also in
production. It is not our code, and we may not send anything to the order backend team without your OK on the exact text.

The text we would send: qa-53-58/BACKEND-NOTE-DRAFT.md (about 10 lines: what happened, where in their code,
a suggested fix and a test).

Options:
A. Send that text to the order backend team as it is. Users: a future failed order would show "Provision failed" and can be
   retried, instead of hanging forever. Cost: a few minutes of their time to read; the fix is a few lines on their side.
B. Do not send. Nothing changes; the next failed order on any environment hangs the same way and someone has to find it again.
C. Send it, but you change the wording first (tell me what to change).

My pick: A, because the bug can hang real customer orders and the fix is small and already described.
